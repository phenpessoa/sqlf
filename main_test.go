package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/phenpessoa/sqlf/internal/format"
)

const (
	unformatted = "create table t (id int);\n"
	formatted   = "CREATE TABLE \"t\" (\n    \"id\"    INTEGER\n);\n"
	broken      = "DROP TABLE IS EXISTS t;\n"
)

func setFlags(t *testing.T, w, l, d, c bool) {
	t.Helper()
	*write, *list, *diffs, *check = w, l, d, c
	t.Cleanup(func() { *write, *list, *diffs, *check = false, false, false, false })
}

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStdinToStdout(t *testing.T) {
	setFlags(t, false, false, false, false)
	var out, errOut bytes.Buffer
	code := run(nil, strings.NewReader(unformatted), &out, &errOut)
	if code != 0 || out.String() != formatted || errOut.Len() != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

func TestStdinParseError(t *testing.T) {
	setFlags(t, false, false, false, false)
	var out, errOut bytes.Buffer
	code := run(nil, strings.NewReader(broken), &out, &errOut)
	if code != 1 || out.Len() != 0 || !strings.HasPrefix(errOut.String(), "<stdin>:1:12: ") {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "a.sql")
	good := filepath.Join(dir, "sub", "b.sql")
	hidden := filepath.Join(dir, ".git", "c.sql")
	other := filepath.Join(dir, "notes.txt")
	putFile(t, bad, unformatted)
	putFile(t, good, formatted)
	putFile(t, hidden, unformatted)
	putFile(t, other, unformatted)

	setFlags(t, false, false, false, true)
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, nil, &out, &errOut); code != 1 {
		t.Fatalf("code=%d, want 1", code)
	}
	if out.String() != bad+"\n" {
		t.Fatalf("out=%q, want only %q", out.String(), bad)
	}
	if readFile(t, bad) != unformatted {
		t.Fatal("--check changed a file")
	}

	out.Reset()
	if code := run([]string{good}, nil, &out, &errOut); code != 0 || out.Len() != 0 {
		t.Fatalf("formatted file: code=%d out=%q", code, out.String())
	}
}

func TestWriteListContinuesPastErrors(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.sql")
	b := filepath.Join(dir, "b.sql")
	putFile(t, a, broken)
	putFile(t, b, unformatted)

	setFlags(t, true, true, false, false)
	var out, errOut bytes.Buffer
	code := run([]string{dir}, nil, &out, &errOut)
	if code != 1 {
		t.Fatalf("code=%d, want 1", code)
	}
	if readFile(t, a) != broken {
		t.Fatal("broken file was changed")
	}
	if readFile(t, b) != formatted {
		t.Fatalf("b.sql = %q", readFile(t, b))
	}
	if out.String() != b+"\n" {
		t.Fatalf("out=%q", out.String())
	}
	if !strings.Contains(errOut.String(), a+":1:12: ") {
		t.Fatalf("err=%q", errOut.String())
	}
}

func TestDiff(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.sql")
	putFile(t, a, unformatted)

	setFlags(t, false, false, true, false)
	var out, errOut bytes.Buffer
	if code := run([]string{a}, nil, &out, &errOut); code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
	want := "--- " + a + ".orig\n+++ " + a + "\n@@ -1,1 +1,3 @@\n" +
		"-create table t (id int);\n+CREATE TABLE \"t\" (\n+    \"id\"    INTEGER\n+);\n"
	if out.String() != want {
		t.Fatalf("diff:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestWriteRejectsStdin(t *testing.T) {
	setFlags(t, true, false, false, false)
	var out, errOut bytes.Buffer
	if code := run(nil, strings.NewReader(unformatted), &out, &errOut); code != 1 {
		t.Fatalf("code=%d, want 1", code)
	}
}

// Files are formatted in parallel, but the output must be the one of a
// serial walk.
func TestManyFilesKeepOrder(t *testing.T) {
	dir := t.TempDir()
	var wantOut, wantErr strings.Builder
	for i := range 300 {
		path := filepath.Join(dir, fmt.Sprintf("%03d.sql", i))
		switch i % 3 {
		case 0:
			putFile(t, path, unformatted)
			fmt.Fprintln(&wantOut, path)
		case 1:
			putFile(t, path, formatted)
		case 2:
			putFile(t, path, broken)
			fmt.Fprintf(&wantErr, "%s:1:12: syntax error at or near \"IS\"\n", path)
		}
	}
	missing := filepath.Join(dir, "missing.sql")
	fmt.Fprintf(&wantErr, "sqlf: stat %s: no such file or directory\n", missing)
	last := filepath.Join(dir, "000.sql")
	fmt.Fprintln(&wantOut, last)

	setFlags(t, false, true, false, false)
	var out, errOut bytes.Buffer
	if code := run([]string{dir, missing, last}, nil, &out, &errOut); code != 1 {
		t.Fatalf("code=%d, want 1", code)
	}
	if out.String() != wantOut.String() {
		t.Errorf("stdout:\n%s\nwant:\n%s", out.String(), wantOut.String())
	}
	if errOut.String() != wantErr.String() {
		t.Errorf("stderr:\n%s\nwant:\n%s", errOut.String(), wantErr.String())
	}
}

// A file named more than once is written by the first path and found
// formatted by the others, however the reads and writes overlap.
func TestWriteSameFileTwice(t *testing.T) {
	src := strings.Repeat(unformatted, 200)
	want := strings.TrimSuffix(strings.Repeat(formatted+"\n", 200), "\n")
	for range 5 {
		dir := t.TempDir()
		a := filepath.Join(dir, "a.sql")
		putFile(t, a, src)
		args := []string{a, a, dir, a}
		if err := os.Symlink(a, filepath.Join(dir, "b.sql")); err == nil {
			args = append(args, filepath.Join(dir, "b.sql"))
		}

		setFlags(t, true, true, false, false)
		var out, errOut bytes.Buffer
		if code := run(args, nil, &out, &errOut); code != 0 || errOut.Len() != 0 {
			t.Fatalf("code=%d err=%q", code, errOut.String())
		}
		if out.String() != a+"\n" {
			t.Fatalf("out=%q, want %q once", out.String(), a)
		}
		if readFile(t, a) != want {
			t.Fatal("wrong content")
		}
	}
}

// The parser needs more stack than the main thread may have.
func TestSmallStackLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sql")
	putFile(t, path, "select 1"+strings.Repeat(" + 1", 1500)+";\n")
	for _, script := range []string{`"$0" < "$1"`, `"$0" -l "$1"`, `"$0" -w "$1"`} {
		cmd := exec.Command("sh", "-c", "ulimit -s 512 || exit 77; "+script, os.Args[0], path)
		cmd.Env = append(os.Environ(), "SQLF_TEST_MAIN=1")
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() == 77 {
			t.Skip("cannot limit the stack")
		}
		if err != nil {
			t.Errorf("%s: %v\n%.300s", script, err, out)
		}
	}
}

// TestMain lets a test run the real program in a new process.
func TestMain(m *testing.M) {
	if os.Getenv("SQLF_TEST_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestPanicFailsOnlyThatFile(t *testing.T) {
	const bad = "select 'panic';\n"
	formatSource = func(src string) (string, error) {
		if src == bad {
			panic("boom")
		}
		return format.Format(src)
	}
	t.Cleanup(func() { formatSource = format.Format })

	dir := t.TempDir()
	a, b, c := filepath.Join(dir, "a.sql"), filepath.Join(dir, "b.sql"), filepath.Join(dir, "c.sql")
	putFile(t, a, unformatted)
	putFile(t, b, bad)
	putFile(t, c, unformatted)

	setFlags(t, true, false, false, false)
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, nil, &out, &errOut); code != 1 {
		t.Errorf("code=%d, want 1", code)
	}
	if want := b + ": internal error: panic: boom; file left unchanged\n"; errOut.String() != want {
		t.Errorf("err=%q, want %q", errOut.String(), want)
	}
	if readFile(t, a) != formatted || readFile(t, b) != bad || readFile(t, c) != formatted {
		t.Errorf("a=%q b=%q c=%q", readFile(t, a), readFile(t, b), readFile(t, c))
	}
}

// Nothing may be written while a file is being formatted, because the parser
// can take the process down.
func TestWritesDoNotOverlapFormatting(t *testing.T) {
	const files = 300
	dir := t.TempDir()
	for i := range files {
		putFile(t, filepath.Join(dir, fmt.Sprintf("%03d.sql", i)), fmt.Sprintf("select   %d;\n", i))
	}
	var formatting, formattedFiles, batches atomic.Int32
	lastSeen := int32(-1)
	formatSource = func(src string) (string, error) {
		formatting.Add(1)
		defer formatting.Add(-1)
		defer formattedFiles.Add(1)
		return format.Format(src)
	}
	writeFile = func(name string, data []byte, perm os.FileMode) error {
		if n := formatting.Load(); n != 0 {
			t.Errorf("%d files are being formatted during a write", n)
		}
		if n := formattedFiles.Load(); n != lastSeen {
			lastSeen = n
			batches.Add(1)
		}
		return os.WriteFile(name, data, perm)
	}
	maxBatch = 200
	t.Cleanup(func() { formatSource, writeFile, maxBatch = format.Format, os.WriteFile, 16<<20 })

	setFlags(t, true, false, false, false)
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, nil, &out, &errOut); code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
	for i := range files {
		if got, want := readFile(t, filepath.Join(dir, fmt.Sprintf("%03d.sql", i))), fmt.Sprintf("SELECT %d;\n", i); got != want {
			t.Errorf("file %d = %q", i, got)
		}
	}
	if batches.Load() < 2 {
		t.Error("everything was written in one batch")
	}
}

// A statement that would overflow the stack of the native parser fails its
// own file only.
func TestTooDeepStatementFailsOnlyThatFile(t *testing.T) {
	dir := t.TempDir()
	a, b, c := filepath.Join(dir, "a.sql"), filepath.Join(dir, "b.sql"), filepath.Join(dir, "c.sql")
	putFile(t, a, unformatted)
	putFile(t, b, "select 1"+strings.Repeat(" + 1", 100_000)+";\n")
	putFile(t, c, unformatted)

	setFlags(t, true, false, false, false)
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, nil, &out, &errOut); code != 1 {
		t.Errorf("code=%d, want 1", code)
	}
	if msg := errOut.String(); !strings.HasPrefix(msg, b+":1:") || !strings.HasSuffix(msg, ": statement is nested too deeply to parse\n") {
		t.Errorf("err=%q", msg)
	}
	if readFile(t, a) != formatted || readFile(t, c) != formatted {
		t.Error("the other files were not formatted")
	}
}

func TestSourceInFlightIsLimited(t *testing.T) {
	var mu sync.Mutex
	var now, peak int
	formatSource = func(src string) (string, error) {
		mu.Lock()
		now += len(src)
		peak = max(peak, now)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		now -= len(src)
		mu.Unlock()
		return src, nil
	}
	t.Cleanup(func() { formatSource = format.Format })

	dir := t.TempDir()
	sizes := []int{maxInFlight / 2, maxInFlight / 3, 10, maxInFlight + 5, 0, maxInFlight / 3, maxInFlight}
	const rounds = 4
	for i := range rounds * len(sizes) {
		name := filepath.Join(dir, fmt.Sprintf("%02d.sql", i))
		if err := os.WriteFile(name, make([]byte, sizes[i%len(sizes)]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for r := range formatAll([]string{dir}, new(sync.RWMutex)) {
		if r.err != nil {
			t.Error(r.err)
		}
		n++
	}
	if n != rounds*len(sizes) {
		t.Errorf("%d results, want %d", n, rounds*len(sizes))
	}
	if peak > maxInFlight+5 {
		t.Errorf("%d bytes were formatted at once, want at most %d", peak, maxInFlight+5)
	}
}

// The cgo parser takes this depth; the WebAssembly one crashes. Either way
// no file may be damaged and a failure must be reported.
func TestDeepStatementNeverDamagesFiles(t *testing.T) {
	dir := t.TempDir()
	deep := "select 1" + strings.Repeat(" + 1", 4500) + ";\n"
	names := []string{"a.sql", "deep.sql", "z.sql"}
	for i, src := range []string{unformatted, deep, unformatted} {
		putFile(t, filepath.Join(dir, names[i]), src)
	}
	cmd := exec.Command(os.Args[0], "-w", dir)
	cmd.Env = append(os.Environ(), "SQLF_TEST_MAIN=1")
	msg, err := cmd.CombinedOutput()
	failed := false
	for i, src := range []string{unformatted, deep, unformatted} {
		got := readFile(t, filepath.Join(dir, names[i]))
		if got == src {
			failed = true
			if !strings.Contains(string(msg), names[i]+": the parser crashed (") &&
				!strings.Contains(string(msg), names[i]+": not formatted") {
				t.Errorf("%s was not formatted and not reported", names[i])
			}
		} else if len(got) < len(src) || !strings.HasSuffix(got, ";\n") {
			t.Errorf("%s was damaged: %d bytes left", names[i], len(got))
		}
	}
	if (err != nil) != failed {
		t.Errorf("exit: %v, but a file was left unformatted: %v\n%.500s", err, failed, msg)
	}
	if n := strings.Count(string(msg), "the parser crashed ("); failed && n != 1 {
		t.Errorf("%d files are named as the cause, want 1:\n%.900s", n, msg)
	}
	if strings.Contains(string(msg), "goroutine ") {
		t.Errorf("crashed with a stack trace:\n%.500s", msg)
	}
}
