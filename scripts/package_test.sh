#!/usr/bin/env bash
# Tests scripts/package.sh with a fake Go toolchain; never runs a real build.
set -euo pipefail

unset SOURCE_DATE_EPOCH
export GOEXPERIMENT=test-only
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
script=$repo/scripts/package.sh
version=v1.2.3
tmp=$(mktemp -d "${TMPDIR:-/tmp}/hobb-package-test.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

mkdir -p "$tmp/bin"
cat >"$tmp/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ -z ${GOEXPERIMENT:-} ]] || exit 93
printf 'GOOS=%s GOARCH=%s CGO_ENABLED=%s GO111MODULE=%s GOTOOLCHAIN=%s GOENV=%s GOFLAGS=%s GOWORK=%s GOAMD64=%s GOARM64=%s\n' \
	"${GOOS-}" "${GOARCH-}" "${CGO_ENABLED-}" "${GO111MODULE-}" "${GOTOOLCHAIN-}" "${GOENV-}" "${GOFLAGS-}" "${GOWORK-}" "${GOAMD64-}" "${GOARM64-}" >>"${FAKE_GO_LOG:?}"
for arg in "$@"; do
	printf 'ARG=%s\n' "$arg" >>"${FAKE_GO_LOG:?}"
done
out=
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
	if [[ ${args[$i]} == -o ]]; then
		((i + 1 < ${#args[@]})) || { echo "fake go: -o has no path" >&2; exit 90; }
		out=${args[$((i + 1))]}
	fi
done
[[ -n $out ]] || { echo "fake go: no -o path" >&2; exit 91; }
mkdir -p "$(dirname "$out")"
printf 'fake hobb for %s/%s\n' "$GOOS" "$GOARCH" >"$out"
chmod +x "$out"
EOF
chmod +x "$tmp/bin/go"

check_archive() {
	local archive=$1 goos=$2 goarch=$3
	local binary=hobb
	[[ $goos == windows ]] && binary=hobb.exe
	python3 - "$archive" "$goos" "$goarch" "$binary" "$repo/LICENSE" "$repo/README.md" <<'PY'
import sys, tarfile, zipfile
archive, goos, goarch, binary, license_path, readme_path = sys.argv[1:]
expected = sorted(["LICENSE", "README.md", binary])
want_binary = f"fake hobb for {goos}/{goarch}\n".encode()
with open(license_path, "rb") as f:
    want_license = f.read()
with open(readme_path, "rb") as f:
    want_readme = f.read()
if archive.endswith(".zip"):
    with zipfile.ZipFile(archive) as zf:
        names = sorted(zf.namelist())
        if names != expected:
            raise SystemExit(f"{archive}: entries {names}, want {expected}")
        if zf.read("LICENSE") != want_license:
            raise SystemExit(f"{archive}: LICENSE differs")
        if zf.read("README.md") != want_readme:
            raise SystemExit(f"{archive}: README.md differs")
        if zf.read(binary) != want_binary:
            raise SystemExit(f"{archive}: binary differs")
else:
    with tarfile.open(archive, "r:gz") as tf:
        names = sorted(tf.getnames())
        if names != expected:
            raise SystemExit(f"{archive}: entries {names}, want {expected}")
        for name, want in (("LICENSE", want_license), ("README.md", want_readme), (binary, want_binary)):
            member = tf.getmember(name)
            got = tf.extractfile(member).read()
            if got != want:
                raise SystemExit(f"{archive}: {name} differs")
PY
}

check_checksums() {
	python3 - "$1" <<'PY'
import hashlib, pathlib, re, sys
root = pathlib.Path(sys.argv[1])
lines = (root / "SHA256SUMS").read_text(encoding="ascii").splitlines()
names = sorted(p.name for p in root.iterdir() if p.name != "SHA256SUMS")
if len(lines) != len(names):
    raise SystemExit(f"SHA256SUMS has {len(lines)} lines, want {len(names)}")
seen = []
for line in lines:
    m = re.fullmatch(r"([0-9a-f]{64})  ([^/\s]+)", line)
    if not m:
        raise SystemExit(f"bad SHA256SUMS line: {line!r}")
    digest, name = m.groups()
    seen.append(name)
    got = hashlib.sha256((root / name).read_bytes()).hexdigest()
    if got != digest:
        raise SystemExit(f"{name}: checksum differs")
if seen != names:
    raise SystemExit(f"SHA256SUMS order {seen}, want sorted {names}")
PY
}

test_packages_all_targets_reproducibly() {
	local out1=$tmp/dist1 out2=$tmp/dist2 log1=$tmp/go1.log log2=$tmp/go2.log
	: >"$log1"
	: >"$log2"

	PATH="$tmp/bin:$PATH" FAKE_GO_LOG="$log1" "$script" "$version" "$out1"
	local names=(
		"hobb_${version}_darwin_amd64.tar.gz"
		"hobb_${version}_darwin_arm64.tar.gz"
		"hobb_${version}_linux_amd64.tar.gz"
		"hobb_${version}_linux_arm64.tar.gz"
		"hobb_${version}_windows_amd64.zip"
		"hobb_${version}_windows_arm64.zip"
	)
	local want=$tmp/want-names got=$tmp/got-names
	printf '%s\n' "${names[@]}" SHA256SUMS | LC_ALL=C sort >"$want"
	(cd "$out1" && find . -mindepth 1 -maxdepth 1 -printf '%f\n') | LC_ALL=C sort >"$got"
	diff -u "$want" "$got" || fail "unexpected package files"

	local target
	for target in linux/amd64 linux/arm64 windows/amd64 windows/arm64 darwin/amd64 darwin/arm64; do
		local goos=${target%/*} goarch=${target#*/}
		local ext=tar.gz
		[[ $goos == windows ]] && ext=zip
		check_archive "$out1/hobb_${version}_${goos}_${goarch}.$ext" "$goos" "$goarch"
	done
	check_checksums "$out1"

	[[ $(grep -c '^GOOS=' "$log1") -eq 6 ]] || fail "fake go was not called for all six targets"
	local want_log=$tmp/want-go got_log=$tmp/got-go
	cat >"$want_log" <<'EOF'
GOOS=darwin GOARCH=amd64
GOOS=darwin GOARCH=arm64
GOOS=linux GOARCH=amd64
GOOS=linux GOARCH=arm64
GOOS=windows GOARCH=amd64
GOOS=windows GOARCH=arm64
EOF
	grep '^GOOS=' "$log1" | sed -E 's/^(GOOS=[^ ]+ GOARCH=[^ ]+).*/\1/' | LC_ALL=C sort >"$got_log"
	diff -u "$want_log" "$got_log" || fail "built targets differ"

	grep -q 'CGO_ENABLED=0 ' "$log1" || fail "CGO_ENABLED=0 missing"
	grep -q 'GO111MODULE=on ' "$log1" || fail "GO111MODULE=on missing"
	grep -q 'GOTOOLCHAIN=local ' "$log1" || fail "GOTOOLCHAIN=local missing"
	grep -q 'GOENV=off ' "$log1" || fail "GOENV=off missing"
	grep -q 'GOFLAGS= ' "$log1" || fail "empty GOFLAGS missing"
	grep -q 'GOWORK=off ' "$log1" || fail "GOWORK=off missing"
	grep -q 'GOAMD64=v1 ' "$log1" || fail "GOAMD64=v1 missing"
	grep -q 'GOARM64=v8.0$' "$log1" || fail "GOARM64=v8.0 missing"
	[[ $(grep -Fxc -- 'ARG=-trimpath' "$log1") -eq 6 ]] || fail "trimpath missing"
	[[ $(grep -Fxc -- 'ARG=-buildvcs=false' "$log1") -eq 6 ]] || fail "buildvcs=false missing"
	[[ $(grep -Fxc -- 'ARG=-ldflags=-s -w -buildid=' "$log1") -eq 6 ]] || fail "reproducible ldflags missing"
	[[ $(grep -Fxc -- 'ARG=./cmd/hobb' "$log1") -eq 6 ]] || fail "build package missing"

	PATH="$tmp/bin:$PATH" FAKE_GO_LOG="$log2" "$script" "$version" "$out2"
	local name
	for name in "${names[@]}" SHA256SUMS; do
		cmp "$out1/$name" "$out2/$name" || fail "second build differs for $name"
	done
	check_checksums "$out2"
}

test_refuses_overwrite() {
	local out=$tmp/existing log=$tmp/overwrite.log
	: >"$log"
	PATH="$tmp/bin:$PATH" FAKE_GO_LOG="$log" "$script" "$version" "$out"
	local before after calls
	before=$(sha256sum "$out/SHA256SUMS")
	calls=$(wc -l <"$log")
	if PATH="$tmp/bin:$PATH" FAKE_GO_LOG="$log" "$script" "$version" "$out" >"$tmp/overwrite.out" 2>"$tmp/overwrite.err"; then
		fail "packaging over existing outputs succeeded"
	fi
	grep -q 'refusing to overwrite' "$tmp/overwrite.err" || fail "missing overwrite refusal message"
	after=$(sha256sum "$out/SHA256SUMS")
	[[ $before == "$after" ]] || fail "existing SHA256SUMS changed"
	[[ $(wc -l <"$log") -eq $calls ]] || fail "builder ran despite existing outputs"
	[[ $(find "$out" -mindepth 1 -maxdepth 1 | wc -l) -eq 7 ]] || fail "existing output directory changed"
}

test_rejects_bad_arguments() {
	if "$script" >/dev/null 2>&1; then
		fail "missing version succeeded"
	fi
	if "$script" '../bad' "$tmp/bad" >/dev/null 2>&1; then
		fail "unsafe version succeeded"
	fi
	"$script" --help >/dev/null || fail "help failed"
}

test_packages_all_targets_reproducibly
test_refuses_overwrite
if SOURCE_DATE_EPOCH=4294967296 PATH="$tmp/bin:$PATH" FAKE_GO_LOG="$tmp/invalid.log" "$script" "$version" "$tmp/invalid" 2>"$tmp/error"; then fail "accepted overflowing timestamp"; fi
[[ ! -e $tmp/invalid.log ]] || fail "invalid timestamp triggered a build"
test_rejects_bad_arguments
echo "package tests passed"
