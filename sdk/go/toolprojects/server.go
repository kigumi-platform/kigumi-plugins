package toolprojects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
)

const (
	// StaleAfter is for how long what was read counts when the server is
	// away since.
	StaleAfter = 24 * time.Hour
	// keepAsked is how long a project is read that somebody asked about and
	// no entity of the index has, such as one that is new.
	keepAsked = time.Hour
	atOnce    = 4 // projects read at once, of one server
)

// State is what is known of a project.
type State[T any] struct {
	Tried   bool
	Data    *T        // nil while unknown, or when missing
	Missing bool      // not there, or it can't be read
	At      time.Time // when that was so
	Err     error     // of the last try, nil when it worked
}

// held is what is kept of a project.
type held[T any] struct {
	State[T]
	refs  map[string]bool      // the entities that show it
	asked map[string]time.Time // others somebody asked about, and when
	reads map[string]bool      // whom the last read was for

	due    time.Time
	now    bool // read it without waiting until then
	digest string
}

// entities are those it is read for.
func (h *held[T]) entities() []string {
	all := maps.Clone(h.refs)
	for ref := range h.asked {
		all[ref] = true
	}
	return slices.Sorted(maps.Keys(all))
}

// server is one server of the tool and the projects that entities use.
type server[T any] struct {
	Server
	p    *Projects[T]
	c    *config[T]
	loop *controller.Controller

	mu       sync.Mutex
	projects map[string]*held[T]
	lastErr  error // of the last call, nil when it worked
}

func (v *server[T]) at(key string) *held[T] {
	h := v.projects[key]
	if h == nil {
		h = &held[T]{refs: map[string]bool{}, asked: map[string]time.Time{}, now: true}
		v.projects[key] = h
	}
	return h
}

// use says that the entity ref shows the project.
func (v *server[T]) use(key, ref string) {
	v.mu.Lock()
	h := v.at(key)
	h.now = h.now || v.p.opts.ByEntity && !h.reads[ref]
	h.refs[ref] = true
	read := h.now
	v.mu.Unlock()
	if read {
		v.loop.Enqueue(key)
	}
}

func (v *server[T]) unuse(key, ref string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if h := v.projects[key]; h != nil {
		delete(h.refs, ref)
	}
}

func (v *server[T]) usedBy(key string) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if h := v.projects[key]; h != nil {
		return slices.Sorted(maps.Keys(h.refs))
	}
	return nil
}

func (v *server[T]) data(key string) *T {
	v.mu.Lock()
	defer v.mu.Unlock()
	if h := v.projects[key]; h != nil {
		return h.Data
	}
	return nil
}

// again reads the project at once, when one of its entities is known.
func (v *server[T]) again(key string) {
	v.mu.Lock()
	h := v.projects[key]
	if h != nil {
		h.now = true
	}
	v.mu.Unlock()
	if h != nil {
		v.loop.Enqueue(key)
	}
}

// look is what is held of the project, for its entity ref. It is read when
// it wasn't yet.
func (v *server[T]) look(key, ref string) State[T] {
	now := v.p.opts.Now()
	v.mu.Lock()
	h := v.projects[key]
	fresh := h == nil
	h = v.at(key)
	if !h.refs[ref] {
		h.asked[ref] = now
	}
	out := h.State
	if v.p.opts.ByEntity && h.Tried && h.Err == nil && !h.Missing && !h.reads[ref] {
		fresh, h.now, out = true, true, State[T]{}
	}
	v.mu.Unlock()
	if fresh {
		v.loop.Enqueue(key)
	}
	if !out.At.IsZero() && now.Sub(out.At) > StaleAfter {
		out.Data, out.Missing = nil, false
	}
	return out
}

func (v *server[T]) reconcile(ctx context.Context, key string) (controller.Result, error) {
	o := &v.p.opts
	now := o.Now()
	v.mu.Lock()
	h := v.projects[key]
	if h == nil {
		v.mu.Unlock()
		return controller.Result{}, nil
	}
	maps.DeleteFunc(h.asked, func(_ string, at time.Time) bool { return now.Sub(at) > keepAsked })
	switch {
	case len(h.refs)+len(h.asked) == 0:
		delete(v.projects, key)
		v.mu.Unlock()
		return controller.Result{}, nil
	case !h.now && now.Before(h.due): // an earlier round's turn
		v.mu.Unlock()
		return controller.Result{}, nil
	}
	h.now = false
	refs := h.entities()
	v.mu.Unlock()

	data, err := v.c.Read(ctx, v.ID, key, refs)
	if ctx.Err() != nil {
		return controller.Result{}, ctx.Err()
	}
	// Not all at the same moment.
	every := o.Timing.ReadEvery
	if data != nil && o.Soon != nil && o.Soon(data) {
		every = min(every, o.Timing.ReadSoon)
	}
	wait := every - rand.N(every/10+1)
	v.mu.Lock()
	h.Tried, h.Err, v.lastErr = true, err, err
	changed := false
	if err != nil {
		h.due = time.Time{} // the next try is not too early
	} else {
		b, _ := json.Marshal(data)
		sum := sha256.Sum256(b)
		digest := hex.EncodeToString(sum[:12])
		changed = h.digest != "" && h.digest != digest
		h.Data, h.Missing, h.At, h.digest = data, data == nil, o.Now(), digest
		h.due = now.Add(wait * 9 / 10)
		h.reads = map[string]bool{}
		for _, ref := range refs {
			h.reads[ref] = true
		}
	}
	v.mu.Unlock()
	v.p.projectRead(v, key, err == nil, changed)
	return controller.Result{RequeueAfter: wait}, err
}
