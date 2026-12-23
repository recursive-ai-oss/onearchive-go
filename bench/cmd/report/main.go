// Command report turns the folder run.sh writes into results.md and
// results.json. Every run in the folder counts, so groups can be measured one
// at a time.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A result is one row in one build, over every pass that measured it.
type result struct {
	Build  string    `json:"build"`
	Group  string    `json:"group"`
	Op     string    `json:"op"`
	Impl   string    `json:"impl"`
	Level  string    `json:"level"`
	MBps   []float64 `json:"mbps"`
	Speed  float64   `json:"mbps_median"`
	Size   int64     `json:"outbytes"`
	Alloc  int64     `json:"bytes_per_op"`
	Allocs int64     `json:"allocs_per_op"`
	Failed bool      `json:"failed,omitempty"`
}

// A verdict sets one competitor row against ours.
type verdict struct {
	Group        string  `json:"group"`
	Op           string  `json:"op"`
	Impl         string  `json:"impl"`
	Setting      string  `json:"setting"`
	Size         int64   `json:"outbytes"`
	Speed        float64 `json:"mbps_pure"`
	DefaultSpeed float64 `json:"mbps_default_build,omitempty"`
	OursLevel    string  `json:"our_level,omitempty"`
	OursSize     int64   `json:"our_outbytes,omitempty"`
	OursSpeed    float64 `json:"our_mbps,omitempty"`
	OursLevels   int     `json:"our_levels_measured"`
	Result       string  `json:"result"`
}

// csharpImpl is how the benchmarks name the rows of the C# libraries.
const csharpImpl = "onearchive-csharp"

var (
	line = regexp.MustCompile(`^BenchmarkRows/(\S+)\s+\d+\s+(.*)$`)
	fail = regexp.MustCompile(`^\s*--- FAIL: BenchmarkRows/(\S+)`)
	cpus = regexp.MustCompile(`-\d+$`)
)

// parse adds the rows of one pass's output to results.
func parse(results map[string]*result, build, output string) {
	get := func(name string) *result {
		parts := strings.SplitN(name, "/", 4)
		if len(parts) != 4 {
			return nil
		}
		// The testing package appends the number of CPUs when it is not one.
		if strings.HasSuffix(parts[0], "-parallel") {
			parts[3] = cpus.ReplaceAllString(parts[3], "")
		}
		key := build + " " + strings.Join(parts, "/")
		if results[key] == nil {
			results[key] = &result{Build: build, Group: parts[0], Op: parts[1], Impl: parts[2], Level: parts[3]}
		}
		return results[key]
	}
	for _, l := range strings.Split(output, "\n") {
		if m := fail.FindStringSubmatch(l); m != nil {
			if r := get(m[1]); r != nil {
				r.Failed = true
			}
			continue
		}
		m := line.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		r := get(m[1])
		if r == nil {
			continue
		}
		fields := strings.Fields(m[2])
		for i := 0; i+1 < len(fields); i += 2 {
			v, err := strconv.ParseFloat(fields[i], 64)
			if err != nil {
				break
			}
			switch fields[i+1] {
			case "MB/s":
				r.MBps = append(r.MBps, v)
				r.Speed = median(r.MBps)
			case "outbytes":
				r.Size = int64(v)
			case "B/op":
				r.Alloc = int64(v)
			case "allocs/op":
				r.Allocs = int64(v)
			}
		}
	}
}

func median(v []float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	return (s[(len(s)-1)/2] + s[len(s)/2]) / 2
}

func encodes(op string) bool { return op == "compress" || op == "write" || op == "train" }

// judge applies the rule to each competitor row of the pure build. A compress
// row is met when some level of ours is at least as fast with output within
// 1% of the competitor's size; a decompress row when ours reads the same stream
// at least as fast.
func judge(results map[string]*result) []verdict {
	var pure []*result
	for _, r := range results {
		if r.Build == "pure" {
			pure = append(pure, r)
		}
	}
	slices.SortFunc(pure, order)
	var verdicts []verdict
	for _, t := range pure {
		if t.Impl == "ours" {
			continue
		}
		v := verdict{Group: t.Group, Op: t.Op, Impl: t.Impl, Setting: t.Level, Size: t.Size, Speed: t.Speed}
		if d := results["default "+t.Group+"/"+t.Op+"/"+t.Impl+"/"+t.Level]; d != nil && !d.Failed {
			v.DefaultSpeed = d.Speed
		}
		var best, smallest *result
		for _, o := range pure {
			if o.Impl != "ours" || o.Group != t.Group || o.Op != t.Op || o.Failed || o.Speed == 0 ||
				!encodes(t.Op) && o.Level != t.Level {
				continue
			}
			v.OursLevels++
			if smallest == nil || o.Size < smallest.Size {
				smallest = o
			}
			if encodes(t.Op) && float64(o.Size) > 1.01*float64(t.Size) {
				continue
			}
			if best == nil || o.Speed > best.Speed {
				best = o
			}
		}
		shown := best
		if shown == nil {
			shown = smallest
		}
		if shown != nil {
			v.OursLevel, v.OursSize, v.OursSpeed = shown.Level, shown.Size, shown.Speed
		}
		switch {
		case t.Failed || t.Speed == 0:
			v.Result = "competitor failed"
		case shown == nil:
			v.Result = "ours not measured"
		case best == nil:
			v.Result = "not met: size"
		case best.Speed < t.Speed:
			v.Result = "not met: speed"
		default:
			v.Result = "met"
		}
		verdicts = append(verdicts, v)
	}
	return verdicts
}

// natural compares names with their numbers as numbers.
func natural(a, b string) int {
	na, ea := strconv.Atoi(a)
	nb, eb := strconv.Atoi(b)
	if ea == nil && eb == nil {
		return na - nb
	}
	return strings.Compare(a, b)
}

func order(a, b *result) int {
	for _, c := range []int{
		strings.Compare(a.Group, b.Group), strings.Compare(a.Op, b.Op), strings.Compare(a.Impl, b.Impl),
		natural(a.Level, b.Level), strings.Compare(a.Build, b.Build),
	} {
		if c != 0 {
			return c
		}
	}
	return 0
}

func num(v float64) string {
	if v == 0 {
		return "-"
	}
	return strconv.FormatFloat(v, 'f', 1, 64)
}

func markdown(results []*result, verdicts []verdict, envs []string) string {
	var b strings.Builder
	b.WriteString("# Benchmarks\n\n")
	if slices.ContainsFunc(envs, func(e string) bool { return strings.Contains(e, "SAMPLE") }) {
		b.WriteString("**Some runs below used a generated sample: these are not results.**\n\n")
	}
	b.WriteString("Speeds are medians in MB/s (10^6 bytes) of uncompressed data. Competitors are compared in their pure-Go build (tags `noasm,purego`); the default build is shown beside it. Ratios are ours over theirs: speed above 1 is faster, size below 1 is smaller. For compress rows, our level is the fastest whose output is within 1% of theirs, else our smallest.\n\n")
	if slices.ContainsFunc(results, func(r *result) bool { return r.Impl == csharpImpl }) {
		b.WriteString("The `" + csharpImpl + "` rows are not a Go competitor: they are the published C# libraries (RecursiveAI.OneCompress and RecursiveAI.OneArchive), the baseline where no Go library is. They have one build, and their B/op is what .NET allocated.\n\n")
	}
	if slices.ContainsFunc(envs, func(e string) bool { return strings.Contains(e, "C# rows: left out") }) {
		b.WriteString("**Some runs below had no .NET SDK: the C# rows were left out of them.**\n\n")
	}
	count := map[string]int{}
	for _, v := range verdicts {
		count[v.Result]++
	}
	for _, k := range []string{"met", "not met: speed", "not met: size", "competitor failed", "ours not measured"} {
		fmt.Fprintf(&b, "- %s: %d\n", k, count[k])
	}
	b.WriteString("\n| group | op | competitor | setting or stream | their size | their MB/s (pure) | their MB/s (default) | our level | our size | our MB/s | size ratio | speed ratio | result |\n|---|---|---|---|--:|--:|--:|---|--:|--:|--:|--:|---|\n")
	for _, v := range verdicts {
		size, speed := 0.0, 0.0
		if v.Size > 0 {
			size = float64(v.OursSize) / float64(v.Size)
		}
		if v.Speed > 0 {
			speed = v.OursSpeed / v.Speed
		}
		level := v.OursLevel
		if encodes(v.Op) && level != "" {
			level += fmt.Sprintf(" (of %d)", v.OursLevels)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %d | %s | %s | %s | %d | %s | %.3f | %.2f | %s |\n", v.Group, v.Op, v.Impl, v.Setting,
			v.Size, num(v.Speed), num(v.DefaultSpeed), level, v.OursSize, num(v.OursSpeed), size, speed, v.Result)
	}
	b.WriteString("\n## Every row\n\n| group | op | implementation | level or stream | build | MB/s | min | max | runs | size | B/op | allocs/op |\n|---|---|---|---|---|--:|--:|--:|--:|--:|--:|--:|\n")
	for _, r := range results {
		if r.Failed {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | FAILED | | | | | | |\n", r.Group, r.Op, r.Impl, r.Level, r.Build)
			continue
		}
		if len(r.MBps) == 0 {
			continue
		}
		allocs := strconv.FormatInt(r.Allocs, 10)
		if r.Impl == csharpImpl {
			allocs = "-" // .NET does not count them
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %s | %d | %d | %d | %s |\n", r.Group, r.Op, r.Impl, r.Level, r.Build,
			num(r.Speed), num(slices.Min(r.MBps)), num(slices.Max(r.MBps)), len(r.MBps), r.Size, r.Alloc, allocs)
	}
	b.WriteString("\n## Runs\n")
	for _, e := range envs {
		fmt.Fprintf(&b, "\n```\n%s\n```\n", strings.TrimRight(e, "\n"))
	}
	return b.String()
}

// write builds the two files of dir from the runs in it.
func write(dir string) error {
	results := map[string]*result{}
	raw, err := filepath.Glob(filepath.Join(dir, "raw", "*.txt"))
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return fmt.Errorf("%s holds no runs", dir)
	}
	for _, path := range raw {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		build, _, _ := strings.Cut(filepath.Base(path), "-")
		parse(results, build, string(data))
	}
	paths, err := filepath.Glob(filepath.Join(dir, "env", "*.txt"))
	if err != nil {
		return err
	}
	var envs []string
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		envs = append(envs, string(data))
	}
	var all []*result
	for _, r := range results {
		all = append(all, r)
	}
	slices.SortFunc(all, order)
	verdicts := judge(results)
	j, err := json.MarshalIndent(map[string]any{"runs": envs, "verdicts": verdicts, "rows": all}, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "results.json"), j, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "results.md"), []byte(markdown(all, verdicts, envs)), 0o644)
}

func main() {
	dir := flag.String("dir", "results", "folder of a run")
	flag.Parse()
	if err := write(*dir); err != nil {
		fmt.Fprintln(os.Stderr, "report:", err)
		os.Exit(1)
	}
}
