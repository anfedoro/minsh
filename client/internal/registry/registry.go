// Package registry owns generation-scoped local service endpoints.
package registry

import (
	"errors"
	"fmt"
	"sync"

	"minsh/client/internal/localservice"
	"minsh/client/internal/model"
	"minsh/client/internal/v2"
)

type Endpoint interface {
	Endpoint() localservice.Endpoint
	Start() error
	Stop() error
	Submit([]byte) error
}

type StatefulEndpoint interface {
	State() (localservice.State, string)
}

type EventSource interface {
	SetEventSink(localservice.EventSink)
}

type Event struct {
	Generation uint64
	LocalID    string
	Payload    []byte
	Reason     string
}

type Factory func(localservice.Config) (Endpoint, error)

type Generation struct {
	ID             uint64
	byLocal        map[string]Endpoint
	localToChannel map[string]string
	channelToLocal map[string]string
	done           chan struct{}
	cancelOnce     sync.Once
}

func (g *Generation) cancel() {
	if g != nil {
		g.cancelOnce.Do(func() { close(g.done) })
	}
}

func (g *Generation) cancelled() bool {
	if g == nil {
		return true
	}
	select {
	case <-g.done:
		return true
	default:
		return false
	}
}

type Registry struct {
	mu        sync.RWMutex
	next      uint64
	current   *Generation
	endpoints []Endpoint
	factory   Factory
	events    chan Event
	eventMu   sync.Mutex
}

func New(endpoints []Endpoint) (*Registry, error) {
	return NewWithFactory(endpoints, nil)
}

func NewWithFactory(endpoints []Endpoint, factory Factory) (*Registry, error) {
	return newWithEventCapacity(endpoints, factory, 256)
}

func NewWithEventCapacity(endpoints []Endpoint, depth int) (*Registry, error) {
	return newWithEventCapacity(endpoints, nil, depth)
}

func newWithEventCapacity(endpoints []Endpoint, factory Factory, depth int) (*Registry, error) {
	if depth <= 0 {
		depth = 256
	}
	r := &Registry{factory: factory, events: make(chan Event, depth)}
	if err := r.replaceLocked(endpoints); err != nil {
		return nil, err
	}
	return r, nil
}

func NewFromConfig(configs []model.ServiceConfig, factory Factory) (*Registry, error) {
	if factory == nil {
		factory = func(c localservice.Config) (Endpoint, error) { return localservice.New(c) }
	}
	items := make([]Endpoint, 0, len(configs))
	for _, c := range configs {
		e, err := factory(localservice.Config{LocalID: c.LocalID, Name: c.Name, Description: c.Description, Command: c.Command, Env: c.Env})
		if err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return NewWithFactory(items, factory)
}

func (r *Registry) Replace(endpoints []Endpoint) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.replaceLocked(endpoints)
}

// ReplaceConfigs constructs a completely new endpoint generation.
func (r *Registry) ReplaceConfigs(configs []model.ServiceConfig) error {
	if r.factory == nil {
		return errors.New("registry has no endpoint factory")
	}
	endpoints := make([]Endpoint, 0, len(configs))
	for _, c := range configs {
		e, err := r.factory(localservice.Config{LocalID: c.LocalID, Name: c.Name, Description: c.Description, Command: c.Command, Env: c.Env})
		if err != nil {
			return err
		}
		endpoints = append(endpoints, e)
	}
	return r.Replace(endpoints)
}

func (r *Registry) replaceLocked(endpoints []Endpoint) error {
	byLocal := make(map[string]Endpoint, len(endpoints))
	for _, endpoint := range endpoints {
		if endpoint == nil {
			return errors.New("nil service endpoint")
		}
		id := endpoint.Endpoint().LocalID
		if _, exists := byLocal[id]; exists {
			return fmt.Errorf("duplicate local id %q", id)
		}
		byLocal[id] = endpoint
	}
	if r.current != nil {
		r.current.cancel()
	}
	for _, endpoint := range r.endpoints {
		_ = endpoint.Stop()
	}
	r.eventMu.Lock()
	for {
		select {
		case <-r.events:
		default:
			r.eventMu.Unlock()
			goto eventsDrained
		}
	}
eventsDrained:
	r.next++
	generation := &Generation{ID: r.next, byLocal: byLocal, localToChannel: map[string]string{}, channelToLocal: map[string]string{}, done: make(chan struct{})}
	r.current = generation
	r.endpoints = append([]Endpoint(nil), endpoints...)
	for _, endpoint := range endpoints {
		if source, ok := endpoint.(EventSource); ok {
			source.SetEventSink(func(event localservice.Event) {
				if event.LocalID == "" {
					return
				}
				r.enqueueEvent(generation, Event{Generation: generation.ID, LocalID: event.LocalID, Payload: append([]byte(nil), event.Payload...)})
			})
		}
	}
	return nil
}

func (r *Registry) enqueueEvent(generation *Generation, event Event) {
	r.eventMu.Lock()
	defer r.eventMu.Unlock()
	select {
	case <-generation.done:
		return
	default:
	}
	select {
	case r.events <- event:
	case <-generation.done:
		return
	}
}

func (r *Registry) Events() <-chan Event { return r.events }

func (r *Registry) Generation() *Generation { r.mu.RLock(); defer r.mu.RUnlock(); return r.current }

func (r *Registry) Inventory() v2.ServiceInventory {
	r.mu.RLock()
	defer r.mu.RUnlock()
	items := make([]v2.ServiceInventoryItem, 0, len(r.endpoints))
	for _, e := range r.endpoints {
		d := e.Endpoint()
		items = append(items, v2.ServiceInventoryItem{LocalID: d.LocalID, Name: d.Name, Description: d.Description, Transport: "stdio"})
	}
	return v2.ServiceInventory{V: v2.Version, Type: "service_inventory", Services: items}
}

func (r *Registry) InstallMappings(items []v2.ServiceChannelMapping) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current == nil {
		return errors.New("registry has no generation")
	}
	local, channel, err := v2.ChannelMaps(items)
	if err != nil {
		return err
	}
	seenLocal, seenChannel := make(map[string]struct{}, len(items)), make(map[string]struct{}, len(items))
	for _, item := range items {
		if _, ok := r.current.byLocal[item.LocalID]; !ok {
			return fmt.Errorf("unknown local id %q", item.LocalID)
		}
		if _, ok := seenLocal[item.LocalID]; ok {
			return fmt.Errorf("duplicate local id %q", item.LocalID)
		}
		if _, ok := seenChannel[item.Channel]; ok {
			return fmt.Errorf("duplicate channel %q", item.Channel)
		}
		seenLocal[item.LocalID], seenChannel[item.Channel] = struct{}{}, struct{}{}
	}
	for id := range local {
		if _, ok := r.current.byLocal[id]; !ok {
			return fmt.Errorf("unknown local id %q", id)
		}
	}
	r.current.localToChannel, r.current.channelToLocal = local, channel
	return nil
}

func (r *Registry) EndpointByLocal(id string) (Endpoint, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.current.byLocal[id]
	return e, ok
}
func (r *Registry) EndpointByChannel(channel string) (Endpoint, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.current.channelToLocal[channel]
	if !ok {
		return nil, false
	}
	e, ok := r.current.byLocal[id]
	return e, ok
}
func (r *Registry) LocalIDByChannel(channel string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.current.channelToLocal[channel]
	return id, ok
}
func (r *Registry) ChannelByLocalID(id string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ch, ok := r.current.localToChannel[id]
	return ch, ok
}

func (r *Registry) Start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current == nil || r.current.cancelled() {
		if err := r.replaceLocked(r.endpoints); err != nil {
			return err
		}
	}
	for _, e := range r.endpoints {
		if err := e.Start(); err != nil {
			continue
		}
	}
	return nil
}
func (r *Registry) Stop() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current != nil {
		r.current.cancel()
	}
	for _, e := range r.endpoints {
		_ = e.Stop()
	}
	r.eventMu.Lock()
	for {
		select {
		case <-r.events:
		default:
			r.eventMu.Unlock()
			return nil
		}
	}
}
