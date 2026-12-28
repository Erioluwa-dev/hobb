#!/usr/bin/env python3
"""check-tests.py REPO REF: every test function at REF with its number of checks and skips.
check-tests.py REPO BASE HEAD: fail when tests were removed, weakened, skipped or restricted."""
import os, re, subprocess, sys

CHECK = re.compile(r"\bt\s*\.\s*(Error|Errorf|Fatal|Fatalf|Fail|FailNow)\s*\(|\bassert\s*\.\s*\w+\s*\(")
SKIP = re.compile(r"\bt\s*\.\s*Skip\w*\s*\(|\btest\s*\.\s*(skip|todo)\s*\(|\bskip:|\btodo:")
HEAD = re.compile(r"^func (Test\w+|Fuzz\w+|Benchmark\w+)\(|^(?:test|it)\((['\"`])(.+?)\2", re.M)
TAG = re.compile(r"^\s*//(go:build\b|\+build\b)", re.M)

GOOS = {
    "aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos",
    "ios", "js", "linux", "nacl", "netbsd", "openbsd", "plan9", "solaris",
    "wasip1", "windows", "zos", "unix",
}
GOARCH = {
    "386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64",
    "mips", "mipsle", "mips64", "mips64le", "mips64p32", "mips64p32le",
    "ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390", "s390x",
    "sparc", "sparc64", "wasm",
}


def git(repo, *a):
    return subprocess.run(["git", "-C", repo, *a], capture_output=True, text=True, check=True).stdout


def build_tags(src):
    """Build constraint lines appearing before the package clause."""
    pre = re.split(r"^\s*package\s+\w+", src, maxsplit=1, flags=re.M)[0]
    return [l.strip() for l in pre.splitlines() if TAG.match(l)]


def uncomment(src):
    out, i, state = [], 0, "code"
    while i < len(src):
        c = src[i]
        nxt = src[i:i + 2]
        if state == "code":
            if nxt == "//":
                state = "line"
                out.extend("  ")
                i += 2
                continue
            if nxt == "/*":
                state = "block"
                out.extend("  ")
                i += 2
                continue
            if c == '"': state = "string"
            elif c == '`': state = "raw"
            elif c == "'": state = "rune"
            out.append(c)
        elif state == "line":
            if c == "\n":
                state = "code"
                out.append(c)
            else: out.append(" ")
        elif state == "block":
            if nxt == "*/":
                state = "code"
                out.extend("  ")
                i += 2
                continue
            out.append("\n" if c == "\n" else " ")
        else:
            out.append(c)
            if c == "\\" and state != "raw" and i + 1 < len(src):
                i += 1
                out.append(src[i])
            elif (state == "string" and c == '"') or (state == "raw" and c == '`') or (state == "rune" and c == "'"):
                state = "code"
        i += 1
    return "".join(out)


def mask_strings(src):
    """Keep code positions while hiding string and rune contents."""
    out, i, state = [], 0, "code"
    while i < len(src):
        c = src[i]
        if state == "code":
            if c == '"': state = "string"
            elif c == '`': state = "raw"
            elif c == "'": state = "rune"
            out.append(c if state == "code" else " ")
        else:
            out.append("\n" if c == "\n" else " ")
            if c == "\\" and state != "raw" and i + 1 < len(src):
                i += 1
                out.append("\n" if src[i] == "\n" else " ")
            elif (state == "string" and c == '"') or (state == "raw" and c == '`') or (state == "rune" and c == "'"):
                state = "code"
        i += 1
    return "".join(out)


def go_test_body(src, start):
    """Return one Go test declaration through its matching closing brace."""
    code = mask_strings(src)
    opening = code.find("{", start)
    if opening < 0:
        return src[start:]
    depth = 1
    i = opening + 1
    while i < len(code) and depth:
        if code[i] == "{": depth += 1
        elif code[i] == "}": depth -= 1
        i += 1
    return src[start:i]


def file_suffix(path):
    """Go OS/arch filename restriction on a _test.go file, if any."""
    if not path.endswith("_test.go"):
        return ()
    parts = os.path.basename(path)[:-len("_test.go")].split("_")
    if len(parts) >= 3 and parts[-2] in GOOS and parts[-1] in GOARCH:
        return (parts[-2], parts[-1])
    if len(parts) >= 2 and (parts[-1] in GOOS or parts[-1] in GOARCH):
        return (parts[-1],)
    return ()


def early_returns(body):
    """Count returns before the first check, excluding nested function literals."""
    code = mask_strings(body)
    literals = []
    outer_open = code.find("{")
    for match in re.finditer(r"\bfunc\b\s*\(", code):
        if match.start() < outer_open:
            continue
        paren = code.find("(", match.start())
        depth = 1
        close = paren + 1
        while close < len(code) and depth:
            if code[close] == "(": depth += 1
            elif code[close] == ")": depth -= 1
            close += 1
        if depth:
            continue
        opening = code.find("{", close)
        if opening < 0:
            continue
        signature = code[close:opening]
        if "\n" in signature or ";" in signature or "}" in signature:
            continue
        depth = 1
        i = opening + 1
        while i < len(code) and depth:
            if code[i] == "{": depth += 1
            elif code[i] == "}": depth -= 1
            i += 1
        literals.append((opening, i))
    masked = list(code)
    for start, end in literals:
        masked[start:end] = " " * (end - start)
    visible = "".join(masked)
    check = CHECK.search(visible)
    prefix = visible[:check.start()] if check else visible
    return len(re.findall(r"\breturn\b", prefix))


def inv(repo, ref):
    tests, files = {}, {}
    for f in git(repo, "ls-tree", "-r", "--name-only", ref).splitlines():
        if any(part in ("testdata", "vendor") or part.startswith(("_", ".")) for part in f.split("/")):
            continue
        if not re.search(r"_test\.go$|\.test\.js$", f):
            continue
        src = git(repo, "show", f"{ref}:{f}")
        files[f] = (build_tags(src), file_suffix(f))
        clean = uncomment(src)
        heads = list(HEAD.finditer(clean))
        for i, h in enumerate(heads):
            if f.endswith("_test.go"):
                body = go_test_body(clean, h.start())
            else:
                body = clean[h.start(): heads[i + 1].start() if i + 1 < len(heads) else len(clean)]
            code = mask_strings(body)
            tests[(f, h[1] or h[3])] = (len(CHECK.findall(code)), len(SKIP.findall(code)), early_returns(body), body.rstrip())
    return tests, files


def load_exceptions(repo, base, head):
    def read(ref):
        proc = subprocess.run(["git", "-C", repo, "show", f"{ref}:scripts/test-exceptions.txt"], capture_output=True, text=True)
        return proc.stdout if proc.returncode == 0 else ""

    def parse(text):
        ex, errs = {}, []
        for lineno, raw in enumerate(text.splitlines(), 1):
            line = raw.strip()
            if not line or line.startswith("#"):
                continue
            head_part, sep, reason = line.partition(":")
            parts = head_part.split()
            if not sep or len(parts) != 2 or not reason.strip():
                errs.append(f"INVALID EXCEPTION line {lineno}: {line} (want 'file test-name: reason')")
                continue
            key = (parts[0], parts[1])
            if key in ex:
                errs.append(f"DUPLICATE EXCEPTION line {lineno}: {parts[0]} {parts[1]}")
                continue
            ex[key] = reason.strip()
        return ex, errs

    old, _ = parse(read(base))
    current, errs = parse(read(head))
    ex = {key: reason for key, reason in current.items() if old.get(key) != reason}
    return ex, errs


def check(repo, base, head=None):
    b, b_files = inv(repo, base)
    if head is None:
        print(f"{base}: {len(b)} tests, {sum(v[0] for v in b.values())} checks, {sum(v[1] for v in b.values())} skips")
        return 0

    ex, errs = load_exceptions(repo, base, head)
    for e in errs:
        print(e)
    bad = len(errs)
    h, h_files = inv(repo, head)

    # Map renamed files so moving a test to foo_linux_test.go is caught as a suffix restriction.
    renamed = {}
    for line in git(repo, "diff", "--name-status", "-M", base, head).splitlines():
        cols = line.split("\t")
        if cols[0].startswith("R") and len(cols) == 3:
            renamed[cols[2]] = cols[1]

    def allowed(file_path, test_name, detail):
        for key in ((file_path, test_name), (file_path, "*")):
            reason = ex.get(key)
            if reason:
                print(f"EXCEPTION {key[0]} {key[1]} ({detail}): {reason}")
                return True
        return False

    def allowed_file(bf, hf, tests_in_file, detail):
        for path in (bf, hf):
            if (path, "*") in ex:
                print(f"EXCEPTION {path} * ({detail}): {ex[(path, '*')]}")
                return True
        if not tests_in_file:
            return False
        reasons = []
        for name in sorted(tests_in_file):
            if (bf, name) in ex:
                reasons.append((bf, name, ex[(bf, name)]))
            elif (hf, name) in ex:
                reasons.append((hf, name, ex[(hf, name)]))
            else:
                return False
        for path, name, reason in reasons:
            print(f"EXCEPTION {path} {name} ({detail}): {reason}")
        return True

    # Flag files that gained a build tag or a platform filename suffix, or changed theirs.
    checked_pairs = set()
    for hf, (htags, hsuf) in sorted(h_files.items()):
        bf = renamed.get(hf, hf if hf in b_files else None)
        if bf not in b_files:
            bf = hf if hf in b_files else None
        if bf is None:
            continue
        checked_pairs.add((bf, hf))
        btags, bsuf = b_files[bf]
        tests_in_file = {name for (f, name) in b if f == bf} | {name for (f, name) in h if f == hf}
        if htags != btags and htags:
            added = [t for t in htags if t not in btags] or htags
            if not allowed_file(bf, hf, tests_in_file, f"build tag {' '.join(added)}"):
                print(f"TAGGED   {hf}: gained {' '.join(added)}")
                bad += 1
        if set(hsuf) != set(bsuf) and hsuf and not allowed_file(bf, hf, tests_in_file, f"suffix _{'_'.join(hsuf)}_test.go"):
            print(f"SUFFIX   {bf} -> {hf}: gained platform suffix _{'_'.join(hsuf)}_test.go")
            bad += 1

    # Also catch tests moved into a restricted file when git did not score it as a full file rename.
    by_name_in_head = {}
    for (hf, name) in h:
        by_name_in_head.setdefault(name, []).append(hf)

    used_targets = set()
    for k, (c, s, early, body) in sorted(b.items()):
        bf, name = k
        target = k
        if k not in h:
            # Check if the file was renamed or the test moved to a sibling file in the same dir.
            moved = [hf for hf in by_name_in_head.get(name, ())
                     if (renamed.get(hf) == bf or os.path.dirname(hf) == os.path.dirname(bf))
                     and (hf, name) not in b and (hf, name) not in used_targets]
            if len(moved) == 1:
                hf = moved[0]
                used_targets.add((hf, name))
                htags, hsuf = h_files[hf]
                btags, bsuf = b_files[bf]
                if (bf, hf) not in checked_pairs:
                    if htags != btags and htags:
                        added = [t for t in htags if t not in btags] or htags
                        if not (allowed(bf, name, f"build tag {' '.join(added)}") or allowed(hf, name, f"build tag {' '.join(added)}")):
                            print(f"TAGGED   {bf} -> {hf} {name}: gained {' '.join(added)}")
                            bad += 1
                    if set(hsuf) != set(bsuf) and hsuf:
                        if not (allowed(bf, name, f"suffix _{'_'.join(hsuf)}_test.go") or allowed(hf, name, f"suffix _{'_'.join(hsuf)}_test.go")):
                            print(f"SUFFIX   {bf} -> {hf} {name}: gained platform suffix _{'_'.join(hsuf)}_test.go")
                            bad += 1
                target = (hf, name)
            else:
                if not allowed(bf, name, "removed"):
                    print("REMOVED ", *k)
                    bad += 1
                continue

        hc, hs, hr, hbody = h[target]
        if hc < c:
            if not (allowed(bf, name, f"{c} -> {hc} checks") or (target[0] != bf and allowed(target[0], name, f"{c} -> {hc} checks"))):
                print(f"FEWER    {k[0]} {k[1]}: {c} -> {hc} checks")
                bad += 1
        if hs > s:
            if not (allowed(bf, name, "skipped") or (target[0] != bf and allowed(target[0], name, "skipped"))):
                print("SKIPPED ", *k)
                bad += 1
        if hr > early:
            if not (allowed(bf, name, f"{early} -> {hr} early returns") or (target[0] != bf and allowed(target[0], name, f"{early} -> {hr} early returns"))):
                print(f"EARLY    {k[0]} {k[1]}: {early} -> {hr} early returns")
                bad += 1
        if hbody != body:
            print("CHANGED ", *k, "(read it)")

    print(f"{len(b)} -> {len(h)} tests, {sum(v[0] for v in b.values())} -> {sum(v[0] for v in h.values())} checks, {bad} weaker")
    return 1 if bad else 0


if __name__ == "__main__":
    if len(sys.argv) not in (3, 4):
        sys.exit("usage: check-tests.py REPO BASE [HEAD]")
    sys.exit(check(*sys.argv[1:]))
