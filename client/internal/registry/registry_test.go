package registry

import (
	"testing"
	"time"

	"minsh/client/internal/localservice"
	"minsh/client/internal/v2"
)

type fakeEndpoint struct {
	descriptor localservice.Endpoint
	submitted  [][]byte
	stopped    int
	sink       localservice.EventSink
}

func (f *fakeEndpoint) Endpoint() localservice.Endpoint          { return f.descriptor }
func (f *fakeEndpoint) Start() error                             { return nil }
func (f *fakeEndpoint) Stop() error                              { f.stopped++; return nil }
func (f *fakeEndpoint) Submit(p []byte) error                    { f.submitted = append(f.submitted, p); return nil }
func (f *fakeEndpoint) SetEventSink(sink localservice.EventSink) { f.sink = sink }

func TestRegistryGenerationMappingsAreConstantTimeLookups(t *testing.T) {
	a := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "a", Name: "A"}}
	b := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "b", Name: "B"}}
	r, err := New([]Endpoint{a, b})
	if err != nil {
		t.Fatal(err)
	}
	first := r.Generation()
	if err := r.InstallMappings([]v2.ServiceChannelMapping{{LocalID: "a", Channel: "ca"}, {LocalID: "b", Channel: "cb"}}); err != nil {
		t.Fatal(err)
	}
	if got, ok := r.LocalIDByChannel("cb"); !ok || got != "b" {
		t.Fatalf("channel lookup = %q, %v", got, ok)
	}
	c := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "a", Name: "new"}}
	if err := r.Replace([]Endpoint{c}); err != nil {
		t.Fatal(err)
	}
	if first == r.Generation() || a.stopped == 0 {
		t.Fatal("replacement did not create and retire a generation")
	}
	if _, ok := r.ChannelByLocalID("a"); ok {
		t.Fatal("old channel mapping survived replacement")
	}
}

func TestRegistryEventBackpressurePreservesServiceEvents(t *testing.T) {
	a := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "a"}}
	b := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "b"}}
	r, err := NewWithEventCapacity([]Endpoint{a, b}, 1)
	if err != nil {
		t.Fatal(err)
	}
	a.sink(localservice.Event{LocalID: "a", Payload: []byte(`{"id":1}`)})
	bDone := make(chan struct{})
	go func() {
		b.sink(localservice.Event{LocalID: "b", Payload: []byte(`{"id":2}`)})
		close(bDone)
	}()
	select {
	case <-bDone:
		t.Fatal("service B event was not backpressured while queue was full")
	case <-time.After(20 * time.Millisecond):
	}
	first := <-r.Events()
	select {
	case <-bDone:
	case <-time.After(time.Second):
		t.Fatal("service B event remained blocked after queue drain")
	}
	second := <-r.Events()
	if first.LocalID != "a" || string(first.Payload) != `{"id":1}` || second.LocalID != "b" || string(second.Payload) != `{"id":2}` {
		t.Fatalf("events=%#v %#v, want lossless A then B delivery", first, second)
	}
	if len(r.events) > cap(r.events) {
		t.Fatalf("event queue exceeded capacity: len=%d cap=%d", len(r.events), cap(r.events))
	}
}

func TestRegistryRepeatedSaturationRemainsBounded(t *testing.T) {
	e := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "svc"}}
	r, err := NewWithEventCapacity([]Endpoint{e}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		e.sink(localservice.Event{LocalID: "svc", Payload: []byte(`{"id":1}`)})
		done := make(chan struct{})
		go func() {
			e.sink(localservice.Event{LocalID: "svc", Payload: []byte(`{"id":2}`)})
			close(done)
		}()
		select {
		case <-done:
			t.Fatal("saturated event send did not block")
		case <-time.After(10 * time.Millisecond):
		}
		if len(r.events) != cap(r.events) {
			t.Fatalf("event queue len=%d cap=%d", len(r.events), cap(r.events))
		}
		<-r.Events()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("event sender did not unblock")
		}
		<-r.Events()
		if len(r.events) > cap(r.events) {
			t.Fatalf("event queue exceeded capacity: len=%d cap=%d", len(r.events), cap(r.events))
		}
	}
}

func TestRegistryReplaceDrainsOldGenerationEvents(t *testing.T) {
	old := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "svc"}}
	r, err := New([]Endpoint{old})
	if err != nil {
		t.Fatal(err)
	}
	old.sink(localservice.Event{LocalID: "svc", Payload: []byte(`{"generation":"old"}`)})
	if len(r.events) != 1 {
		t.Fatalf("old event queue length=%d, want 1", len(r.events))
	}

	fresh := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "svc"}}
	if err := r.Replace([]Endpoint{fresh}); err != nil {
		t.Fatal(err)
	}
	if len(r.events) != 0 {
		t.Fatalf("replacement retained %d old events", len(r.events))
	}
	fresh.sink(localservice.Event{LocalID: "svc", Payload: []byte(`{"generation":"new"}`)})
	event := <-r.Events()
	if event.Generation != r.Generation().ID || string(event.Payload) != `{"generation":"new"}` {
		t.Fatalf("new event=%#v, want current generation new payload", event)
	}
}

func TestRegistryReplaceCancelsBlockedSinkAndBindsFreshGeneration(t *testing.T) {
	old := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "old"}}
	r, err := NewWithEventCapacity([]Endpoint{old}, 1)
	if err != nil {
		t.Fatal(err)
	}
	old.sink(localservice.Event{LocalID: "old", Payload: []byte(`{"id":1}`)})
	blocked := make(chan struct{})
	go func() {
		old.sink(localservice.Event{LocalID: "old", Payload: []byte(`{"id":2}`)})
		close(blocked)
	}()
	select {
	case <-blocked:
		t.Fatal("old sink was not blocked")
	case <-time.After(20 * time.Millisecond):
	}
	fresh := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "fresh"}}
	done := make(chan error, 1)
	go func() { done <- r.Replace([]Endpoint{fresh}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Replace deadlocked with blocked sink")
	}
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("blocked stale sink did not cancel")
	}
	fresh.sink(localservice.Event{LocalID: "fresh", Payload: []byte(`{"id":3}`)})
	event := <-r.Events()
	if event.LocalID != "fresh" || string(event.Payload) != `{"id":3}` {
		t.Fatalf("event=%#v, want fresh generation event", event)
	}
}

func TestRegistryStopCancelsBlockedSinkAndStartRebindsGeneration(t *testing.T) {
	e := &fakeEndpoint{descriptor: localservice.Endpoint{LocalID: "svc"}}
	r, err := NewWithEventCapacity([]Endpoint{e}, 1)
	if err != nil {
		t.Fatal(err)
	}
	oldGeneration := r.Generation().ID
	e.sink(localservice.Event{LocalID: "svc", Payload: []byte(`{"id":1}`)})
	blocked := make(chan struct{})
	go func() {
		e.sink(localservice.Event{LocalID: "svc", Payload: []byte(`{"id":2}`)})
		close(blocked)
	}()
	select {
	case <-blocked:
		t.Fatal("sink was not blocked")
	case <-time.After(20 * time.Millisecond):
	}
	stopDone := make(chan error, 1)
	go func() { stopDone <- r.Stop() }()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop deadlocked with blocked sink")
	}
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("blocked sink did not cancel on Stop")
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	if r.Generation().ID == oldGeneration || r.Generation().cancelled() {
		t.Fatal("Start did not bind a fresh active generation")
	}
}
