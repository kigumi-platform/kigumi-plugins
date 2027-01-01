// Command load measures kigumi under load: it makes up a company, starts
// kigumi with its plugins and a PostgreSQL of its own, uses it as many people
// would, and tells what missed its goal. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// options are what the command line asks for.
type options struct {
	entities, live int
	people         []int
	each           time.Duration
	rounds         int
	phases         []string
	kigumi, out    string
	keep           bool
	replicas       int
	leaveFree      int64
}

var allPhases = []string{"people", "change", "live", "events", "memory"}

func main() {
	if os.Getenv("KIGUMI_LISTEN") != "" { // core runs it as a plugin; see plugin.go
		if err := servePlugin(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	o, err := readOptions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	r, err := run(ctx, o)
	stop()
	if r != nil {
		r.print(os.Stdout)
		if e := r.write(o.out); err == nil {
			err = e
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(2)
	}
	if r.missed() > 0 {
		os.Exit(1)
	}
}

func readOptions() (o options, err error) {
	people, phases, free := "", "", 0
	flag.IntVar(&o.entities, "entities", 1000, "how many entities the made-up company has, about")
	flag.StringVar(&people, "people", "50,200,500", "how many people use it at once, one measurement for each")
	flag.IntVar(&o.live, "live", 1000, "open pages that wait for live updates")
	flag.IntVar(&o.replicas, "replicas", 1, "how many replicas of kigumi share the work, behind a load balancer")
	flag.DurationVar(&o.each, "for", 20*time.Second, "how long each number of people uses it")
	flag.IntVar(&o.rounds, "rounds", 6, "changes of the catalog for the memory phase")
	flag.StringVar(&phases, "phases", strings.Join(allPhases, ","), "what to measure after the start")
	flag.StringVar(&o.kigumi, "kigumi", "../../../kigumi/bin/kigumi", "the kigumi command")
	flag.StringVar(&o.out, "out", "", "also write the results to this file, as JSON")
	flag.IntVar(&free, "leave-free", 2048, "stop when this machine has fewer MB of memory left")
	flag.BoolVar(&o.keep, "keep", false, "keep the folder with the company, settings and log")
	flag.Parse()
	if flag.NArg() > 0 {
		return o, fmt.Errorf("unknown argument %q", flag.Arg(0))
	}
	o.leaveFree = int64(free) << 20
	for _, p := range strings.Split(people, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < 1 {
			return o, fmt.Errorf("-people is numbers such as 50,200, not %q", people)
		}
		o.people = append(o.people, n)
	}
	for _, p := range strings.Split(phases, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if !slices.Contains(allPhases, p) {
			return o, fmt.Errorf("-phases is some of %s, not %q", strings.Join(allPhases, ","), p)
		}
		o.phases = append(o.phases, p)
	}
	if o.entities < 100 || o.live < 1 || o.rounds < 4 || o.each < time.Second {
		return o, errors.New("-entities is at least 100, -live 1, -rounds 4 and -for 1s")
	}
	if o.replicas < 1 || o.replicas > 5 {
		return o, errors.New("-replicas is 1 to 5")
	}
	if o.kigumi, err = filepath.Abs(o.kigumi); err != nil {
		return o, err
	}
	if _, err := os.Stat(o.kigumi); err != nil {
		return o, fmt.Errorf("%w: build it with make -C ../kigumi build, or say where it is with -kigumi", err)
	}
	return o, nil
}

// share gives the server the first half of the CPUs and this program the
// rest, so that they don't slow each other down. It answers the server's, ""
// when they can't be shared out.
func share() string {
	n := runtime.NumCPU()
	if _, err := exec.LookPath("taskset"); err != nil || n < 4 {
		return ""
	}
	if exec.Command("taskset", "-a", "-c", "-p", fmt.Sprintf("%d-%d", n/2, n-1), strconv.Itoa(os.Getpid())).Run() != nil {
		return ""
	}
	runtime.GOMAXPROCS(n - n/2)
	return fmt.Sprintf("0-%d", n/2-1)
}

func run(ctx context.Context, o options) (*report, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	dir, err := os.MkdirTemp("", "kigumi-load-")
	if err != nil {
		return nil, err
	}
	plugins, err := filepath.Abs("../..")
	if err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	s := &server{dir: dir, plugins: plugins, kigumi: o.kigumi, self: self, cpus: share()}
	for range o.replicas {
		s.replicas = append(s.replicas, &replica{})
	}
	defer func() {
		s.stop()
		if o.keep {
			fmt.Println("kept", dir)
		} else {
			_ = os.RemoveAll(dir)
		}
	}()
	go guard(ctx, o.leaveFree, cancel)

	say("making up a company of about %d entities", o.entities)
	c, err := makeCompany(filepath.Join(dir, "company"), o.entities)
	if err != nil {
		return nil, err
	}
	r := newReport(o, c, s.cpus)
	fail := func(what string, err error) (*report, error) {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		return r, fmt.Errorf("%s: %w\nthe end of kigumi's log:\n%s", what, err, s.logTail(2000))
	}
	say("starting PostgreSQL")
	if err := s.startDatabase(ctx); err != nil {
		return fail("PostgreSQL", err)
	}
	accounts := accountsFor(c, o)
	say("adding %d people who can sign in", len(accounts))
	if err := s.prepare(ctx, accounts); err != nil {
		return fail("setup", err)
	}

	say("starting kigumi")
	began := time.Now()
	if err := s.start(ctx); err != nil {
		return fail("start", err)
	}
	r.set("start.answers", time.Since(began))
	if err := s.catalogComplete(ctx, float64(c.entries)); err != nil {
		return fail("start", err)
	}
	r.set("start.catalog", time.Since(began))
	r.goal("The whole catalog is there within a minute of the start", time.Since(began), time.Minute)
	say("waiting for the scorecard's results")
	if err := s.scorecardDone(ctx, float64(c.measured())); err != nil {
		return fail("scorecards", err)
	}
	r.set("start.scorecards", time.Since(began))
	r.goal("Every entity has its scorecard result within 5 minutes of the start", time.Since(began), 5*time.Minute)
	say("waiting for what runs, and how long it is supported")
	if err := s.softwareKnown(ctx, float64(c.counts["Component"]+c.counts["Resource"])); err != nil {
		return fail("end of life", err)
	}
	r.set("start.endOfLife", time.Since(began))
	r.goal("How long everything that runs is supported is known within 10 minutes of the start", time.Since(began), 10*time.Minute)
	say("waiting for what to fix first")
	if err := s.problemsKnown(ctx, float64(c.counts["Component"])); err != nil {
		return fail("security", err)
	}
	r.set("start.security", time.Since(began))
	r.goal("What to fix first is known for everything within 15 minutes of the start", time.Since(began), 15*time.Minute)
	mem := &memory{}
	go mem.follow(ctx, s.pids())
	defer func() { _, r.Memory = mem.read() }()

	say("signing in")
	ps, err := signInAll(ctx, s, r, accounts, c)
	if err != nil {
		return fail("sign-in", err)
	}
	b := &bench{o: o, c: c, s: s, r: r, mem: mem, people: ps}
	for _, p := range o.phases {
		f := map[string]func(context.Context) error{"people": b.usePhase, "change": b.changePhase, "live": b.livePhase, "events": b.eventsPhase, "memory": b.memoryPhase}[p]
		if err := f(ctx); err != nil {
			return fail(p, err)
		}
		if ctx.Err() != nil {
			return fail(p, ctx.Err())
		}
	}
	return r, nil
}

// bench is what the phases work with.
type bench struct {
	o      options
	c      *company
	s      *server
	r      *report
	mem    *memory
	people []*visitor
}

// guard cancels the run before this machine has no memory left for anything
// else.
func guard(ctx context.Context, least int64, cancel context.CancelCauseFunc) {
	for {
		if n, ok := available(); ok && n < least {
			cancel(fmt.Errorf("stopped: this machine has only %d MB of memory left (-leave-free)", n>>20))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

var began = time.Now()

// say tells what happens now, and how many seconds after the start.
func say(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%4.0fs  "+format+"\n", append([]any{time.Since(began).Seconds()}, args...)...)
}
