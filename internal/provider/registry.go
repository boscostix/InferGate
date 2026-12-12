package provider

import (
	"errors"
	"sort"
	"sync"
)

type Entry struct {
	Provider       Provider
	Enabled        bool
	Weight         int
	MaxConcurrency int
	EstimatedCost  float64
}

type Target struct {
	Entry
	Model string
}

type binding struct{ id, model string }

type Registry struct {
	mu        sync.RWMutex
	providers map[string]Entry
	models    map[string][]binding
}

func NewRegistry() *Registry {
	return &Registry{providers: make(map[string]Entry), models: make(map[string][]binding)}
}

func (r *Registry) Register(e Entry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.Provider == nil || e.Provider.Name() == "" || e.Weight <= 0 {
		return errors.New("invalid provider or weight")
	}
	id := e.Provider.Name()
	if _, ok := r.providers[id]; ok {
		return errors.New("duplicate provider " + id)
	}
	r.providers[id] = e
	return nil
}

func (r *Registry) Lookup(id string) (Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.providers[id]
	return e, ok
}

func (r *Registry) Bind(alias, id, model string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.providers[id]; !ok || alias == "" || model == "" {
		return errors.New("invalid mapping for " + alias)
	}
	for _, b := range r.models[alias] {
		if b.id == id && b.model == model {
			return errors.New("duplicate mapping for " + alias)
		}
	}
	r.models[alias] = append(r.models[alias], binding{id, model})
	return nil
}

func (r *Registry) Candidates(alias string, need Capabilities) ([]Target, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	bindings, ok := r.models[alias]
	if !ok {
		return nil, Failure(404)
	}
	var targets []Target
	for _, b := range bindings {
		e := r.providers[b.id]
		caps := e.Provider.Capabilities()
		if e.Enabled && (!need.Chat || caps.Chat) && (!need.Streaming || caps.Streaming) {
			targets = append(targets, Target{e, b.model})
		}
	}
	if len(targets) == 0 {
		return nil, Failure(503)
	}
	return targets, nil
}

func (r *Registry) Models() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var names []string
	for name, bindings := range r.models {
		for _, b := range bindings {
			e := r.providers[b.id]
			if e.Enabled && e.Provider.Capabilities().Chat {
				names = append(names, name)
				break
			}
		}
	}
	sort.Strings(names)
	return names
}
