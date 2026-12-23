package main

import "testing"

func TestJudge(t *testing.T) {
	results := map[string]*result{}
	parse(results, "pure", `
BenchmarkRows/c/compress/ours/1    1  5 ns/op  300.00 MB/s  1200 outbytes  1 B/op  2 allocs/op
BenchmarkRows/c/compress/ours/2    1  5 ns/op  200.00 MB/s  1009 outbytes
BenchmarkRows/c/compress/ours/10   1  5 ns/op   50.00 MB/s   900 outbytes
BenchmarkRows/c/compress/x/fastest=1  1  5 ns/op  150.00 MB/s  1000 outbytes
BenchmarkRows/c/compress/x/max=9   1  5 ns/op   60.00 MB/s   905 outbytes
BenchmarkRows/c/compress/x/tiny=0  1  5 ns/op   10.00 MB/s   100 outbytes
BenchmarkRows/c/decompress/ours/s-6  1  5 ns/op  400.00 MB/s  1000 outbytes
BenchmarkRows/c/decompress/x/s-6   1  5 ns/op  500.00 MB/s  1000 outbytes
--- FAIL: BenchmarkRows/c/decompress/y/s-6
BenchmarkRows/c-parallel/compress/x/max=9-16  1  5 ns/op  60.00 MB/s  905 outbytes
`)
	parse(results, "default", "BenchmarkRows/c/compress/x/max=9   1  5 ns/op   90.00 MB/s   905 outbytes\n")
	want := map[string]string{
		"c compress fastest=1":      "met 2",             // the faster level 1 is too large
		"c compress max=9":          "not met: speed 10", // only level 10 is small enough
		"c compress tiny=0":         "not met: size 10",
		"c decompress s-6":          "not met: speed s-6",
		"c-parallel compress max=9": "ours not measured ",
	}
	for _, v := range judge(results) {
		if v.Impl == "y" {
			if v.Result != "competitor failed" {
				t.Errorf("y: %s", v.Result)
			}
			continue
		}
		key := v.Group + " " + v.Op + " " + v.Setting
		if got := v.Result + " " + v.OursLevel; got != want[key] {
			t.Errorf("%s: %q, want %q", key, got, want[key])
		}
		delete(want, key)
		if key == "c compress max=9" && v.DefaultSpeed != 90 {
			t.Errorf("default build speed %v", v.DefaultSpeed)
		}
	}
	if len(want) != 0 {
		t.Errorf("no verdict for %v", want)
	}
}
