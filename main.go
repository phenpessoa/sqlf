// sqlf formats PostgreSQL .sql files in one fixed style.
//
// Usage:
//
//	sqlf [flags] [path ...]
//
// With no paths, sqlf formats standard input to standard output. A
// directory is walked recursively for *.sql files, skipping directories
// whose names start with a dot. sqlf only works with PostgreSQL SQL syntax.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/phenpessoa/sqlf/internal/diff"
	"github.com/phenpessoa/sqlf/internal/format"
	"github.com/phenpessoa/sqlf/internal/pgparse"
)

var (
	write = flag.Bool("w", false, "write result to the file instead of stdout")
	list  = flag.Bool("l", false, "list files whose formatting differs")
	diffs = flag.Bool("d", false, "print diffs instead of the formatted file")
	check = flag.Bool("check", false, "list files whose formatting differs and exit 1 if any")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: sqlf [flags] [path ...]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if os.Getenv("GOGC") == "" {
		// The process is short-lived: trade some memory for fewer
		// collections.
		debug.SetGCPercent(400)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		memoryLimit = 512 << 20
		debug.SetMemoryLimit(memoryLimit)
	}
	code := make(chan int)
	go func() { code <- run(flag.Args(), os.Stdin, os.Stdout, os.Stderr) }()
	os.Exit(<-code)
}

// This keeps all other goroutines off the main thread. The user can limit its
// stack, and the native parser needs a lot of it.
func init() { runtime.LockOSThread() }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		if *write {
			_, _ = fmt.Fprintln(stderr, "sqlf: cannot use -w with standard input")
			return 1
		}
		src, err := io.ReadAll(stdin)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "sqlf: %v\n", err)
			return 1
		}
		allowMemory(int64(len(src)))
		r := newResult("<stdin>")
		r.setSource(src, nil)
		return exitCode(!r.emit(stdout, stderr))
	}

	failed := false
	// The parser can crash the process, which must not happen while a file is
	// half written. So files are written in batches, and nothing is formatted
	// in the meantime.
	var writing sync.RWMutex
	var batch []*result
	size := 0
	flush := func() {
		writing.Lock()
		defer writing.Unlock()
		for _, r := range batch {
			r.refresh()
			if !r.emit(stdout, stderr) {
				failed = true
			}
		}
		clear(batch)
		batch, size = batch[:0], 0
	}
	for r := range formatAll(args, &writing) {
		if !*write {
			if !r.emit(stdout, stderr) {
				failed = true
			}
			continue
		}
		batch = append(batch, r)
		size += len(r.src) + len(r.out)
		if size >= maxBatch {
			flush()
		}
	}
	flush()
	return exitCode(failed)
}

func exitCode(failed bool) int {
	if failed {
		return 1
	}
	return 0
}

// result is the outcome of one input.
type result struct {
	name    string
	src     []byte // nil if out is src, unless out is printed
	out     string
	changed bool
	err     error // from walking, reading or formatting; the fields above are only valid without one

	size       int64 // of the file, as counted by formatAll
	readFailed bool
	done       chan struct{} // closed when the result is ready
}

var errUnfinished = errors.New("internal error: not formatted")

func newResult(name string) *result {
	return &result{name: name, err: errUnfinished, done: make(chan struct{})}
}

// failure is a result that only reports err.
func failure(err error) *result {
	r := &result{err: err, readFailed: true, done: make(chan struct{})}
	close(r.done)
	return r
}

func (r *result) load() {
	src, err := os.ReadFile(r.name)
	r.setSource(src, err)
}

func (r *result) setSource(src []byte, err error) {
	r.src, r.out, r.changed, r.err, r.readFailed = nil, "", false, err, err != nil
	if err != nil {
		return
	}
	out, err := safeFormat(string(src))
	if err != nil {
		r.err = err
		return
	}
	r.changed = out != string(src)
	if r.changed || printing() {
		r.src, r.out = src, out
	}
}

// printing reports whether the flags ask for the formatted text itself.
func printing() bool { return !*list && !*write && !*diffs && !*check }

// memoryLimit makes the garbage collector run more often again when GOGC gets
// expensive. It is 0 if the user set a limit.
var memoryLimit int64

// allowMemory raises the limit for a large file, which needs more in any case.
// It must not be called concurrently.
func allowMemory(size int64) {
	if need := size * 256; memoryLimit != 0 && need > memoryLimit {
		memoryLimit = need
		debug.SetMemoryLimit(need)
	}
}

// These are replaced in tests.
var (
	formatSource = format.Format
	writeFile    = os.WriteFile
)

// safeFormat turns a panic into an error, so that it fails one file and not
// the run.
func safeFormat(src string) (out string, err error) {
	defer func() {
		switch p := recover().(type) {
		case nil:
		case *pgparse.CrashError:
			out, err = "", p
		default:
			out, err = "", fmt.Errorf("internal error: panic: %v; file left unchanged", p)
		}
	}()
	return formatSource(src)
}

// refresh formats the file again if it is not what was formatted: another
// path of the same run can name the same file, and may have written it, or
// the user may have edited it in the meantime.
func (r *result) refresh() {
	if !r.changed {
		return // it will not be written
	}
	if info, err := os.Stat(r.name); err == nil && !info.Mode().IsRegular() {
		return // a pipe can be read only once
	}
	src, err := os.ReadFile(r.name)
	switch {
	case err == nil && string(src) == r.out:
		r.changed = false
	case err != nil || !bytes.Equal(src, r.src):
		r.setSource(src, err)
	}
}

// maxInFlight limits the source bytes that are formatted at the same time.
// Formatting takes a few hundred bytes of memory per source byte. Large files
// use several cores by themselves, so they lose little by waiting.
const maxInFlight = 2 << 20

// maxWaiting limits the source bytes of the files that formatAll has started
// but not yielded.
const maxWaiting = 16 << 20

// maxBatch is the size of the texts that are kept in memory before they are
// written.
var maxBatch = 16 << 20 // changed in tests

// budget is a semaphore for one acquiring goroutine. A request for more than
// all of it takes all of it.
type budget struct {
	mu          sync.Mutex
	cond        *sync.Cond
	total, free int64
}

func newBudget(n int64) *budget {
	b := &budget{total: n, free: n}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *budget) acquire(n int64) {
	n = min(n, b.total)
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.free < n {
		b.cond.Wait()
	}
	b.free -= n
}

func (b *budget) release(n int64) {
	n = min(n, b.total)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.free += n
	b.cond.Signal()
}

// formatAll formats the files that args name, several at a time, and yields
// the results in the order of a serial walk. It never writes to a file, and
// does not read or format while the caller holds writing.
func formatAll(args []string, writing *sync.RWMutex) iter.Seq[*result] {
	return func(yield func(*result) bool) {
		workers := runtime.GOMAXPROCS(0)
		slots := make(chan struct{}, workers)
		inFlight, waiting := newBudget(maxInFlight), newBudget(maxWaiting)
		// The queue bounds how far the workers run ahead of the reader.
		queue := make(chan *result, 4*workers)
		go func() {
			defer close(queue)
			walk(args, func(r *result) {
				queue <- r
			}, func(path string) {
				r := newResult(path)
				if info, err := os.Stat(path); err == nil {
					r.size = info.Size()
				}
				allowMemory(r.size)
				waiting.acquire(r.size)
				slots <- struct{}{}
				inFlight.acquire(r.size)
				go func() {
					defer close(r.done)
					defer func() {
						inFlight.release(r.size)
						<-slots
					}()
					writing.RLock()
					defer writing.RUnlock()
					r.load()
				}()
				queue <- r
			})
		}()
		for r := range queue {
			<-r.done
			waiting.release(r.size)
			if !yield(r) {
				return
			}
		}
	}
}

// walk calls file for every input file, in order, and fail for every path
// that cannot be walked.
func walk(args []string, fail func(*result), file func(path string)) {
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			fail(failure(err))
			continue
		}
		if !info.IsDir() {
			file(arg)
			continue
		}
		err = filepath.WalkDir(arg, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != arg && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(d.Name(), ".sql") {
				file(path)
			}
			return nil
		})
		if err != nil {
			fail(failure(err))
		}
	}
}

// emit prints or writes a result as the flags ask, and reports whether the
// input succeeded. Under -check, a file that needs formatting counts as a
// failure.
func (r *result) emit(stdout, stderr io.Writer) bool {
	name, src, out, changed := r.name, r.src, r.out, r.changed
	if r.readFailed {
		_, _ = fmt.Fprintf(stderr, "sqlf: %v\n", r.err)
		return false
	}
	if r.err != nil {
		var fe *format.Error
		if errors.As(r.err, &fe) && fe.Line > 0 {
			_, _ = fmt.Fprintf(stderr, "%s:%d:%d: %s\n", name, fe.Line, fe.Col, fe.Msg)
		} else {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", name, r.err)
		}
		return false
	}
	ok := true

	if changed && (*list || *check) {
		_, _ = fmt.Fprintln(stdout, name)
	}
	if changed && *check {
		ok = false
	}
	if changed && *write {
		info, err := os.Stat(name)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "sqlf: %v\n", err)
			return false
		}
		if err := writeFile(name, []byte(out), info.Mode().Perm()); err != nil {
			_, _ = fmt.Fprintf(stderr, "sqlf: %v\n", err)
			return false
		}
	}
	if changed && *diffs {
		_, _ = fmt.Fprint(stdout, diff.Unified(name+".orig", name, string(src), out))
	}
	if printing() {
		_, _ = io.WriteString(stdout, out)
	}
	return ok
}
