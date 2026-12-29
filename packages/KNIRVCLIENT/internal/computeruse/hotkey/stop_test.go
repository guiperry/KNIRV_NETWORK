package hotkey

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

// fakeKeys is a KeySource that lets the test press the key by hand.
type fakeKeys struct {
	regErr     error
	panicReg   bool
	onPress    func()
	registered int
	unreg      int
}

func (f *fakeKeys) Register(onPress func()) error {
	if f.panicReg {
		panic("no display")
	}
	f.registered++
	if f.regErr != nil {
		return f.regErr
	}
	f.onPress = onPress
	return nil
}

func (f *fakeKeys) Unregister() error {
	f.unreg++
	return nil
}

func (f *fakeKeys) press() {
	if f.onPress != nil {
		f.onPress()
	}
}

// countStop counts Stop calls.
type countStop struct {
	mu sync.Mutex
	n  int
}

func (c *countStop) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
}

func (c *countStop) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func TestBindActiveAndPressCallsStopOnce(t *testing.T) {
	keys := &fakeKeys{}
	stop := &countStop{}
	b := Bind(keys, stop)
	if st := b.Status(); !st.Active || st.Reason != "" {
		t.Fatalf("status = %+v, want active with no reason", st)
	}
	keys.press()
	if got := stop.count(); got != 1 {
		t.Fatalf("Stop calls = %d, want 1", got)
	}
}

func TestRegisterErrorDegradesQuietly(t *testing.T) {
	keys := &fakeKeys{regErr: errors.New("wayland: no global grab")}
	stop := &countStop{}
	b := Bind(keys, stop)
	st := b.Status()
	if st.Active {
		t.Fatal("active after register error")
	}
	if !strings.HasPrefix(st.Reason, "hotkey unavailable: ") || !strings.Contains(st.Reason, "wayland") {
		t.Fatalf("reason = %q", st.Reason)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Close on inactive binding: %v", err)
	}
	if keys.unreg != 0 {
		t.Fatal("Unregister called on inactive binding")
	}
}

func TestPlatformPanicIsContained(t *testing.T) {
	keys := &fakeKeys{panicReg: true}
	b := Bind(keys, &countStop{})
	st := b.Status()
	if st.Active || !strings.Contains(st.Reason, "platform panic") {
		t.Fatalf("status = %+v", st)
	}
}

func TestNilSourceOrStopIsInactive(t *testing.T) {
	if st := Bind(nil, &countStop{}).Status(); st.Active || st.Reason == "" {
		t.Fatalf("nil source: %+v", st)
	}
	if st := Bind(&fakeKeys{}, nil).Status(); st.Active || st.Reason == "" {
		t.Fatalf("nil stop: %+v", st)
	}
}

func TestCloseUnregistersAndIgnoresLatePress(t *testing.T) {
	keys := &fakeKeys{}
	stop := &countStop{}
	b := Bind(keys, stop)
	late := keys.onPress
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if keys.unreg != 1 {
		t.Fatalf("Unregister calls = %d, want 1", keys.unreg)
	}
	if st := b.Status(); st.Active || st.Reason != "hotkey closed" {
		t.Fatalf("status after close = %+v", st)
	}
	late() // a key event that raced Close
	if got := stop.count(); got != 0 {
		t.Fatalf("Stop after Close = %d, want 0", got)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	keys := &fakeKeys{}
	b := Bind(keys, &countStop{})
	_ = b.Close()
	_ = b.Close()
	if keys.unreg != 1 {
		t.Fatalf("Unregister calls = %d, want 1", keys.unreg)
	}
}

func TestBindingHasNoGrantPath(t *testing.T) {
	// The package API must not offer any way to grant, enable or revoke. Only
	// Close, Status and Rebind are exported on Binding. Rebind only swaps the
	// stop chord (T-1018 settings); it grants nothing. The only other capability
	// is the Stopper given to Bind, whose single method is Stop.
	typ := reflect.TypeOf(&Binding{})
	var got []string
	for i := 0; i < typ.NumMethod(); i++ {
		got = append(got, typ.Method(i).Name)
	}
	sort.Strings(got)
	if want := []string{"Close", "Rebind", "Status"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("exported Binding methods = %v, want %v", got, want)
	}
	stopType := reflect.TypeOf((*Stopper)(nil)).Elem()
	if stopType.NumMethod() != 1 || stopType.Method(0).Name != "Stop" {
		t.Fatalf("Stopper methods changed: %d", stopType.NumMethod())
	}
}

func TestPressAfterCloseDoesNotStop(t *testing.T) {
	keys := &fakeKeys{}
	stop := &countStop{}
	b := Bind(keys, stop)
	_ = b.Close()
	keys.press()
	if got := stop.count(); got != 0 {
		t.Fatalf("Stop after Close = %d, want 0", got)
	}
}
