#!/usr/bin/env bash
# Builds reproducible release archives for Linux, Windows and Darwin on amd64
# and arm64, plus SHA256SUMS. Does not publish anything.
#
#   scripts/package.sh <version> [output-dir]
#
# output-dir defaults to dist/ in this repository. An existing output file is
# never replaced. SOURCE_DATE_EPOCH sets archive file times (default 1980-01-01).
set -euo pipefail

usage() {
	cat <<'EOF'
usage: scripts/package.sh <version> [output-dir]

Builds six Go binaries (linux, windows, darwin; amd64 and arm64) into
LICENSE/README/binary archives with a SHA256SUMS file.

  version       release label for the archive names, e.g. v0.1.0
  output-dir    where to write archives and SHA256SUMS (default: dist/)
  SOURCE_DATE_EPOCH  fixed UTC time for archive entries (default: 315532800)

Refuses to overwrite any existing archive or SHA256SUMS file.
EOF
}

die() {
	echo "package.sh: $*" >&2
	exit 1
}

case ${1-} in
-h | --help)
	usage
	exit 0
	;;
esac
if (($# < 1 || $# > 2)); then
	usage >&2
	exit 2
fi

version=$1
outdir=${2-}
start_dir=$(pwd)
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
if [[ ! $version =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*$ ]]; then
	die "version must start with a letter or digit and contain only letters, digits, '.', '_', '+' or '-'"
fi
if [[ -z $outdir ]]; then
	outdir=$repo/dist
elif [[ $outdir != /* ]]; then
	outdir=$start_dir/$outdir
fi
while [[ $outdir == */ && $outdir != / ]]; do
	outdir=${outdir%/}
done

[[ -f $repo/LICENSE ]] || die "missing $repo/LICENSE"
[[ -f $repo/README.md ]] || die "missing $repo/README.md"
command -v go >/dev/null 2>&1 || die "go is not on PATH"
command -v python3 >/dev/null 2>&1 || die "python3 is not on PATH"

epoch=${SOURCE_DATE_EPOCH:-315532800}
[[ $epoch =~ ^[0-9]+$ ]] || die "SOURCE_DATE_EPOCH must be a non-negative integer"

python3 -c 'import sys; sys.exit(int(sys.argv[1]) > 4294967295)' "$epoch" ||
    die "SOURCE_DATE_EPOCH exceeds the gzip timestamp range"

targets=(
	linux/amd64
	linux/arm64
	windows/amd64
	windows/arm64
	darwin/amd64
	darwin/arm64
)
output_names=()
for target in "${targets[@]}"; do
	goos=${target%/*}
	goarch=${target#*/}
	ext=tar.gz
	[[ $goos == windows ]] && ext=zip
	output_names+=("hobb_${version}_${goos}_${goarch}.$ext")
done

if [[ -e $outdir && ! -d $outdir ]]; then
	die "output path is not a directory: $outdir"
fi
for name in "${output_names[@]}" SHA256SUMS; do
	if [[ -e $outdir/$name || -L $outdir/$name ]]; then
		die "refusing to overwrite existing $outdir/$name"
	fi
done

mkdir -p -- "$outdir"
stage=$(mktemp -d "$outdir/.package.XXXXXX")
installed=()
cleanup() {
	local status=$?
	trap - EXIT
	if ((status != 0)); then
		local name
		for name in "${installed[@]}"; do
			rm -f -- "$outdir/$name"
		done
	fi
	rm -rf -- "$stage"
	exit "$status"
}
trap cleanup EXIT

mkdir -p "$stage/release"

for target in "${targets[@]}"; do
	goos=${target%/*}
	goarch=${target#*/}
	binary=hobb
	[[ $goos == windows ]] && binary=hobb.exe
	input_dir=$stage/input/${goos}_${goarch}
	mkdir -p "$input_dir"
	cp -- "$repo/LICENSE" "$input_dir/LICENSE"
	cp -- "$repo/README.md" "$input_dir/README.md"

	(
		cd "$repo"
		env \
			LC_ALL=C \
			TZ=UTC \
			SOURCE_DATE_EPOCH="$epoch" \
			CGO_ENABLED=0 \
			GOOS="$goos" \
			GOARCH="$goarch" \
			GO111MODULE=on \
			GOAMD64=v1 \
			GOARM64=v8.0 \
			GOTOOLCHAIN=local \
			GOEXPERIMENT= GOENV=off \
			GOFLAGS= \
			GOWORK=off \
			go build -trimpath -buildvcs=false '-ldflags=-s -w -buildid=' -o "$input_dir/$binary" ./cmd/hobb
	)
	[[ -f $input_dir/$binary ]] || die "go build produced no binary for $goos/$goarch"

	archive=${goos}_${goarch}
	ext=tar.gz
	[[ $goos == windows ]] && ext=zip
	python3 - "$ext" "$stage/release/hobb_${version}_${goos}_${goarch}.$ext" "$epoch" "$input_dir" "$binary" <<'PY'
import gzip, os, shutil, sys, tarfile, time, zipfile

fmt, outpath, epoch_text, root, binary = sys.argv[1:]
epoch = int(epoch_text)
entries = (("LICENSE", 0o644), ("README.md", 0o644), (binary, 0o755))
if fmt == "tar.gz":
    with open(outpath, "wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", fileobj=raw, mtime=epoch, compresslevel=9) as gz:
            with tarfile.open(fileobj=gz, mode="w", format=tarfile.USTAR_FORMAT) as tf:
                for name, mode in entries:
                    path = os.path.join(root, name)
                    info = tarfile.TarInfo(name)
                    info.size = os.path.getsize(path)
                    info.mtime = epoch
                    info.mode = mode
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    with open(path, "rb") as src:
                        tf.addfile(info, src)
elif fmt == "zip":
    zepoch = max(epoch, 315532800)
    tm = time.gmtime(zepoch)
    date_time = (tm.tm_year, tm.tm_mon, tm.tm_mday, tm.tm_hour, tm.tm_min, tm.tm_sec)
    with zipfile.ZipFile(outpath, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as zf:
        for name, mode in entries:
            path = os.path.join(root, name)
            info = zipfile.ZipInfo(name, date_time=date_time)
            info.compress_type = zipfile.ZIP_DEFLATED
            info.create_system = 3
            info.external_attr = (0o100000 | mode) << 16
            info.flag_bits = 0
            info.extra = b""
            info.comment = b""
            with open(path, "rb") as src, zf.open(info, "w") as dst:
                shutil.copyfileobj(src, dst)
else:
    raise SystemExit(f"unknown archive format: {fmt}")
PY
	chmod 0644 "$stage/release/hobb_${version}_${goos}_${goarch}.$ext"
done

python3 - "$stage/release" <<'PY'
import hashlib, os, sys

root = sys.argv[1]
names = sorted(name for name in os.listdir(root) if name != "SHA256SUMS")
lines = []
for name in names:
    digest = hashlib.sha256()
    with open(os.path.join(root, name), "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            digest.update(chunk)
    lines.append(f"{digest.hexdigest()}  {name}\n")
with open(os.path.join(root, "SHA256SUMS"), "w", encoding="ascii", newline="\n") as f:
    f.writelines(lines)
PY
chmod 0644 "$stage/release/SHA256SUMS"

for name in "${output_names[@]}" SHA256SUMS; do
	if [[ -e $outdir/$name || -L $outdir/$name ]]; then
		die "refusing to overwrite existing $outdir/$name"
	fi
done
for name in "${output_names[@]}" SHA256SUMS; do
	if ! ln -- "$stage/release/$name" "$outdir/$name"; then
		die "could not install $outdir/$name"
	fi
	installed+=("$name")
done

echo "packaged ${#output_names[@]} archives in $outdir"
