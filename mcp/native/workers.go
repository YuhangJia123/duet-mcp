package main

import (
	"encoding/json"
	"fmt"
	"slices"
)

// A worker is one [provider, channel] pair a job can run on: a provider
// (worker CLI config: backend, home, model) together with one upstream channel.
// An override maps a role to an ordered worker list; a job starts on the first
// worker with capacity and fails over down the list when a worker is rate
// limited or its upstream is unavailable, across providers as well.
type pair struct {
	prov string
	cfg  ProviderConfig
	ch   ChannelConfig // zero Name: the provider has no channels
}

// key names the pair's concurrency pool and cooldown.
func (l pair) key() string {
	if l.ch.Name == "" {
		return l.prov
	}
	return l.ch.poolKey(l.prov)
}

func (l pair) limit() int {
	if l.ch.Name != "" {
		return l.ch.MaxConcurrency
	}
	if l.cfg.MaxConcurrency > 0 {
		return l.cfg.MaxConcurrency
	}
	return 4
}

// WorkerRef names one worker in an override: ["provider","channel"], or
// ["provider"] for a provider without channels.
type WorkerRef struct{ Prov, Channel string }

func (w *WorkerRef) UnmarshalJSON(b []byte) error {
	var parts []string
	if err := json.Unmarshal(b, &parts); err != nil || len(parts) < 1 || len(parts) > 2 {
		return fmt.Errorf(`a worker is ["provider","channel"], got %s`, b)
	}
	w.Prov = parts[0]
	if len(parts) == 2 {
		w.Channel = parts[1]
	}
	return nil
}

func (w WorkerRef) MarshalJSON() ([]byte, error) {
	if w.Channel == "" {
		return json.Marshal([]string{w.Prov})
	}
	return json.Marshal([]string{w.Prov, w.Channel})
}

// Workers is an override's ordered worker list.
type Workers []WorkerRef

// validate checks every worker names a configured provider and, exactly when
// the provider has channels, one of its channels.
func (l Workers) validate(providers map[string]ProviderConfig) error {
	if len(l) == 0 {
		return fmt.Errorf("empty worker list")
	}
	for _, w := range l {
		p, ok := providers[w.Prov]
		if !ok {
			return fmt.Errorf("worker %v: unknown provider %q", w, w.Prov)
		}
		switch {
		case len(p.Channels) == 0 && w.Channel != "":
			return fmt.Errorf("worker %v: provider %q has no channels; write [%q]", w, w.Prov, w.Prov)
		case len(p.Channels) > 0 && w.Channel == "":
			return fmt.Errorf("worker %v: provider %q has channels; write [%q,%q]", w, w.Prov, w.Prov, p.Channels[0].Name)
		case len(p.Channels) > 0 && !slices.ContainsFunc(p.Channels, func(ch ChannelConfig) bool { return ch.Name == w.Channel }):
			return fmt.Errorf("worker %v: provider %q has no channel %q", w, w.Prov, w.Channel)
		}
	}
	return nil
}

// expand turns the list into concrete workers in order, skipping disabled
// channels and repeats.
func (l Workers) expand(providers map[string]ProviderConfig) []pair {
	var out []pair
	seen := map[string]bool{}
	for _, w := range l {
		p := providers[w.Prov]
		x := pair{prov: w.Prov, cfg: p}
		if len(p.Channels) > 0 {
			i := slices.IndexFunc(p.activeChannels(), func(ch ChannelConfig) bool { return ch.Name == w.Channel })
			if i < 0 {
				continue
			}
			x.ch = p.activeChannels()[i]
		}
		if !seen[x.key()] {
			seen[x.key()] = true
			out = append(out, x)
		}
	}
	return out
}

// providerWorkers lists every channel of a provider as workers, the form the
// default provider runs on.
func providerWorkers(prov string, p ProviderConfig) Workers {
	if len(p.Channels) == 0 {
		return Workers{{Prov: prov}}
	}
	out := make(Workers, len(p.Channels))
	for i, ch := range p.Channels {
		out[i] = WorkerRef{prov, ch.Name}
	}
	return out
}

// sameProvider keeps the workers of the provider that owns a resumed thread:
// the worker it last ran on, else the first worker's provider.
func sameProvider(workers []pair, stickyKey string) []pair {
	prov := workers[0].prov
	for _, l := range workers {
		if l.key() == stickyKey {
			prov = l.prov
		}
	}
	var out []pair
	for _, l := range workers {
		if l.prov == prov {
			out = append(out, l)
		}
	}
	return out
}
