// The rows of the published C# libraries, for the formats that no other Go
// library covers. They are timed by the program in csharp/, one process per row,
// which run.sh builds and names in BENCH_CSHARP.

package bench

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// csharpImpl is the implementation name of the C# rows.
const csharpImpl = "onearchive-csharp"

// csharpRow turns a row of ours into the same row of the C# library: kind and
// args tell the program what to run, and the check stays ours.
func csharpRow(r row, level, kind string, args ...string) row {
	r.impl, r.asm, r.enc = csharpImpl, false, nil
	if r.op != "decompress" {
		r.level = level
	}
	r.csharp = append([]string{kind}, args...)
	return r
}

func arg(name string, value any) string { return fmt.Sprintf("%s=%v", name, value) }

// scratch holds the files that pass between the two programs.
var scratch struct {
	dir    string
	inputs map[*input]string
}

func TestMain(m *testing.M) {
	code := m.Run()
	if scratch.dir != "" {
		os.RemoveAll(scratch.dir)
	}
	os.Exit(code)
}

func scratchPath(name string) (string, error) {
	if scratch.dir == "" {
		dir, err := os.MkdirTemp("", "bench-csharp")
		if err != nil {
			return "", err
		}
		scratch.dir, scratch.inputs = dir, map[*input]string{}
	}
	return filepath.Join(scratch.dir, name), nil
}

// passing writes data that only the row at hand needs, over the last row's.
func passing(name string, data []byte) (string, error) {
	path, err := scratchPath(name)
	if err != nil {
		return "", err
	}
	return path, os.WriteFile(path, data, 0o644)
}

// inputFile writes in once: its bytes, and for an input of members their
// lengths and names beside it.
func inputFile(in *input) (string, error) {
	if path, ok := scratch.inputs[in]; ok {
		return path, nil
	}
	path, err := scratchPath("input-" + strconv.Itoa(len(scratch.inputs)))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, in.data, 0o644); err != nil {
		return "", err
	}
	if len(in.files) > 0 {
		var list strings.Builder
		for _, f := range in.files {
			fmt.Fprintf(&list, "%d %s\n", len(f.data), f.name)
		}
		if err := os.WriteFile(path+".files", []byte(list.String()), 0o644); err != nil {
			return "", err
		}
	}
	scratch.inputs[in] = path
	return path, nil
}

// process is the C# program, serving one row.
type process struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func startCSharp(args []string) (*process, error) {
	dotnet := os.Getenv("BENCH_DOTNET")
	if dotnet == "" {
		dotnet = "dotnet"
	}
	cmd := exec.Command(dotnet, append([]string{os.Getenv("BENCH_CSHARP")}, args...)...)
	// One processor, as the Go rows run, and a collector that works on the
	// thread that allocates.
	cmd.Env = append(os.Environ(), "DOTNET_PROCESSOR_COUNT=1", "DOTNET_gcServer=0", "DOTNET_gcConcurrent=0")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &process{cmd, in, bufio.NewReader(out)}, nil
}

// ask sends one command and returns the fields after "ok".
func (p *process) ask(command ...any) ([]string, error) {
	fields := make([]string, len(command))
	for i, c := range command {
		fields[i] = fmt.Sprint(c)
	}
	// A failed write means the program is gone: what it said is still read.
	_, werr := io.WriteString(p.in, strings.Join(fields, "\t")+"\n")
	line, err := p.out.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("the C# program ended: %w", errors.Join(werr, err))
	}
	reply := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
	if reply[0] != "ok" {
		return nil, fmt.Errorf("the C# program: %s", strings.Join(reply, " "))
	}
	return reply[1:], nil
}

func (p *process) close() {
	p.in.Close()
	p.cmd.Wait()
}

// A timing is what the C# program measured: it times itself, so that passing
// commands and files to it is not counted.
type timing struct {
	elapsed   time.Duration
	allocated int64 // by the last run
}

// prepareCSharp is prepare for a row of the C# library: it warms the program up
// on the small input and checks what it made, as for the other rows.
func prepareCSharp(r row, full, small *input) (_ *job, err error) {
	// What the program is given, and what its output must pass.
	var smallIn, fullIn string
	var fullStream []byte
	switch {
	case r.op == "train":
		records := func(name string, in *input) (string, error) {
			train, _ := samples(in.data)
			var all []byte
			for _, s := range train {
				all = append(all, s...)
			}
			return passing(name, all)
		}
		if smallIn, err = records("records-small", small); err == nil {
			fullIn, err = records("records", full)
		}
	case r.encodes():
		if smallIn, err = inputFile(small); err == nil {
			fullIn, err = inputFile(full)
		}
	default:
		var s []byte
		if s, err = stream(r, small); err != nil {
			return nil, err
		}
		if fullStream, err = stream(r, full); err != nil {
			return nil, err
		}
		if smallIn, err = passing("stream-small", s); err == nil {
			fullIn, err = passing("stream", fullStream)
		}
	}
	if err != nil {
		return nil, err
	}
	output, err := scratchPath("output")
	if err != nil {
		return nil, err
	}

	p, err := startCSharp(r.csharp)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			p.close()
		}
	}()
	size := 0 // the judged size of an encoded output
	checked := func(in *input) error {
		out, err := os.ReadFile(output)
		if err != nil {
			return err
		}
		switch {
		case r.judge != nil:
			size, err = r.judge(out, in)
			return err
		case r.encodes():
			size = len(out)
			return check(r.dec(), out, in.data)
		}
		size = len(fullStream)
		return check(func(dst io.Writer, src []byte, _ int) error { _, err := dst.Write(src); return err }, out, in.data)
	}
	if _, err := p.ask("warm", smallIn, len(small.data), output); err != nil {
		return nil, err
	}
	if err := checked(small); err != nil {
		return nil, fmt.Errorf("check before timing: %w", err)
	}

	bytes := len(full.data)
	if r.op == "train" {
		train, _ := samples(full.data)
		bytes = len(train) * sampleSize
	}
	t := &timing{}
	return &job{
		bytes:  bytes,
		timing: t,
		run: func() error {
			reply, err := p.ask("run", fullIn, len(full.data))
			if err != nil {
				return err
			}
			if len(reply) != 3 {
				return fmt.Errorf("the C# program answered %q", reply)
			}
			ns, err := strconv.ParseInt(reply[0], 10, 64)
			if err != nil {
				return err
			}
			t.elapsed += time.Duration(ns)
			t.allocated, err = strconv.ParseInt(reply[2], 10, 64)
			return err
		},
		verify: func() error {
			if _, err := p.ask("save", output); err != nil {
				return err
			}
			return checked(full)
		},
		size:  func() int { return size },
		close: p.close,
	}, nil
}
