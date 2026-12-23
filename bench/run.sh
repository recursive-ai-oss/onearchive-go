#!/bin/sh
# Measures onearchive against other Go libraries. See README.md.
set -eu

usage() {
	echo "usage: run.sh [-o dir] [-n passes] [-c cache] [-i file.tar | -s bytes] @group|regexp...
       run.sh list" >&2
	exit 2
}

# Each group is meant to finish in under 20 minutes with the default passes.
groups() {
	cat <<'END'
deflate          ^(flate|gzip|zlib)/
containers       ^(zip|tar)/
deflate64-low    ^deflate64/(decompress/|compress/[a-z-]+/(level=)?[0-4]$)
deflate64-high   ^deflate64/compress/[a-z-]+/(level=)?[5-9]$
lz4              ^lz4/
zstd-low         ^zstd(-oneshot)?/(decompress/|compress/(ours/(fast[0-9]|[1-9])$|klauspost/(fastest|default|better)=))
zstd-high        ^zstd(-oneshot)?/compress/(ours/1[0-8]$|klauspost/max=)
zstd-ultra       ^zstd/compress/ours/(19|2[0-2])$
zstd-train       ^zstd/train/
zstd-parallel    ^zstd-parallel/
brotli-low       ^brotli/(decompress/|compress/(ours/[0-6]$|[a-z]+/(fastest|default)=))
brotli-mid       ^brotli/compress/ours/[7-9]$
brotli-q10       ^brotli/compress/ours/10$
brotli-q11       ^brotli/compress/ours/11$
brotli-q11-andy  ^brotli/compress/andybalholm/max=
brotli-q11-brrr  ^brotli/compress/brrr/max=
lzma-low         ^lzma/(decompress/|compress/(ours/[0-4]$|ulikunitz/(fastest|default)=))
lzma-high        ^lzma/compress/(ours/[5-9]$|ulikunitz/max=)
xz-low           ^xz/(decompress/|compress/(ours/[0-4]$|ulikunitz/(fastest|default)=))
xz-high          ^xz/compress/(ours/[5-9]$|ulikunitz/max=)
xz-parallel      ^xz-parallel/
lzip-low         ^lzip/(decompress/|compress/(ours/[0-4]$|sorairolake/(fastest|default)=))
lzip-high        ^lzip/compress/(ours/[5-9]$|sorairolake/max=)
bzip2            ^bzip2/
ppmd-low         ^ppmd/(decompress/|compress/[a-z-]+/(level=)?[1-4]$)
ppmd-high        ^ppmd/compress/[a-z-]+/(level=)?[5-9]$
ppmd-i-low       ^ppmd-i/(decompress/|compress/[a-z-]+/(level=)?[1-4]$)
ppmd-i-high      ^ppmd-i/compress/[a-z-]+/(level=)?[5-9]$
lzx              ^lzx/
7z-read          ^7z/read/
7z-write-low     ^7z/write/(ours/[1-4]$|unxed/|onearchive-csharp/level=[1-4]$)
7z-write-mid     ^7z/write/[a-z-]+/(level=)?[56]$
7z-write-high    ^7z/write/[a-z-]+/(level=)?[7-9]$
END
}

here=$(pwd)
bench=$(cd "$(dirname "$0")" && pwd)
out=$bench/results
passes=3
cache=${BENCH_CACHE:-$HOME/.cache/onearchive-bench}
input=
sample=
benchtime=1s
while getopts o:n:c:i:s: opt; do
	case $opt in
	o) out=$OPTARG ;;
	n) passes=$OPTARG ;;
	c) cache=$OPTARG ;;
	i) input=$OPTARG ;;
	s) sample=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ $# -gt 0 ] || usage
if [ "$1" = list ]; then
	groups
	exit 0
fi

filter=
for arg; do
	case $arg in
	@*)
		re=$(groups | awk -v g="${arg#@}" '$1 == g { print $2 }')
		[ -n "$re" ] || { echo "run.sh: no group $arg (see run.sh list)" >&2; exit 2; }
		;;
	*) re=$arg ;;
	esac
	filter=${filter:+$filter|}$re
done

absolute() { case $1 in /*) echo "$1" ;; *) echo "$here/$1" ;; esac }
out=$(absolute "$out")
cache=$(absolute "$cache")
[ -z "$input" ] || input=$(absolute "$input")
mkdir -p "$out/raw" "$out/env" "$cache/streams" "$cache/bin"

export GOTOOLCHAIN="${GOTOOLCHAIN:-local}" GOWORK=off
cd "$bench"
pure=noasm,purego
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM

sha() { if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi | cut -c1-64; }
load() { cat /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg; }
cpu() { sed -n 's/^model name[^:]*: //p' /proc/cpuinfo 2>/dev/null | head -1 | grep . || sysctl -n machdep.cpu.brand_string; }
# The benchmarks are test files, so their dependencies need -test.
deps() { go list -deps -test -tags "$1" -f "$2" . | LC_ALL=C sort -u; }
asm() { deps "$1" '{{if and (not .Standard) .SFiles}}{{.ImportPath}}{{end}}' | tr '\n' ' '; }

go test -c -tags "$pure" -o "$work/pure.test" .
go test -c -o "$work/default.test" .
go build -o "$work/report" ./cmd/report
left=$(asm "$pure")
[ -z "$left" ] || { echo "run.sh: the pure build still has assembly in: $left" >&2; exit 1; }

# The LZX stream is made by another project's compressor, run as a program.
lzx=github.com/kukrimate/lzx-go/tools/cab@v0.0.0-20261209154355-446345b9ebc2
if [ ! -x "$cache/bin/cab" ]; then
	GOBIN="$cache/bin" GOFLAGS= go install "$lzx"
fi
export BENCH_LZXTOOL="$cache/bin/cab"

# The C# libraries are the baseline where no Go library is. Their rows need a
# .NET SDK of version 10 or later, and are left out without one.
unset BENCH_CSHARP
dotnet=$(command -v "${BENCH_DOTNET:-dotnet}" || true)
if [ -n "$dotnet" ] && "$dotnet" --list-sdks 2>/dev/null | grep -q '^[1-9][0-9]\.'; then
	"$dotnet" publish csharp/Bench.csproj -c Release -p:RestoreLockedMode=true \
		--artifacts-path "$cache/dotnet" -o "$work/csharp" >"$work/publish.log" 2>&1 ||
		{ cat "$work/publish.log" >&2; echo "run.sh: the C# program does not build" >&2; exit 1; }
	export BENCH_CSHARP="$work/csharp/Bench.dll" BENCH_DOTNET="$dotnet"
	csharp=$("$dotnet" "$BENCH_CSHARP" version)
else
	csharp="left out: no .NET 10 SDK was found"
	echo "run.sh: C# rows $csharp" >&2
fi

if [ -n "$sample" ]; then
	export BENCH_SAMPLE="$sample"
	unset BENCH_INPUT
	data="SAMPLE of $sample bytes, not a result"
	benchtime=1x
else
	[ -n "$input" ] || input=$(go run ./cmd/corpus -dir "$cache/corpus")
	export BENCH_INPUT="$input"
	data="$(basename "$input"), $(wc -c <"$input" | tr -d ' ') bytes, SHA-256 $(sha <"$input")"
fi
export BENCH_FILTER="$filter" BENCH_CACHE="$cache/streams"
# Streams to be decoded are made once for both builds, and again when a source
# file changes.
BENCH_STREAM_KEY=$(find "$bench/.." -name .cache -prune -o -type f \( -name '*.go' -o -name go.mod -o -name go.sum \) -print | LC_ALL=C sort | while read -r f; do cat "$f"; done | sha | cut -c1-16)
export BENCH_STREAM_KEY

stamp=$(date -u +%Y%m%dT%H%M%SZ)-$$
env_file=$out/env/$stamp.txt
{
	echo "run $stamp"
	echo "data: $data"
	echo "filter: $filter"
	echo "passes: $passes"
	echo "system: $(uname -srm)"
	echo "cpu: $(cpu)"
	echo "cores: $(getconf _NPROCESSORS_ONLN)"
	go version
	echo "C# rows: $csharp"
	echo "pure build tags: $pure (no assembly outside the standard library)"
	echo "assembly in the default build: $(asm '')"
	echo "sources: $BENCH_STREAM_KEY"
	deps "$pure" '{{with .Module}}{{if .Version}}{{.Path}} {{.Version}}{{end}}{{end}}'
	echo "load before: $(load)"
} >"$env_file"

status=0
# pass build number parallel: one run of one binary. The main rows run on one
# CPU, the parallel ones on all.
pass() {
	log=$out/raw/$1-$stamp-$2-$3.txt
	set -- "$1" "$2" "$3" -test.run='^$' -test.bench=. -test.benchmem -test.benchtime="$benchtime" -test.timeout=0
	[ "$3" = 1 ] || set -- "$@" -test.cpu=1
	build=$1 n=$2 par=$3
	shift 3
	only=0
	[ "$build" = pure ] || only=1
	start=$(date +%s)
	if ! BENCH_PARALLEL=$par BENCH_ASM_ONLY=$only "$work/$build.test" "$@" >"$log" 2>&1; then
		status=1
		echo "run.sh: failures in $log:" >&2
		grep -A3 -e '--- FAIL' -e '^panic' -e '^fatal error' "$log" | head -20 >&2
	fi
	echo "pass $n, $build build, parallel=$par: $(($(date +%s) - start)) s, load $(load)" | tee -a "$env_file"
}

i=1
while [ "$i" -le "$passes" ]; do
	# The order of the builds alternates from pass to pass.
	if [ $((i % 2)) = 1 ]; then builds="pure default"; else builds="default pure"; fi
	for build in $builds; do
		pass "$build" "$i" 0
		pass "$build" "$i" 1
	done
	i=$((i + 1))
done
echo "load after: $(load)" >>"$env_file"
"$work/report" -dir "$out"
echo "wrote $out/results.md and $out/results.json"
exit $status
