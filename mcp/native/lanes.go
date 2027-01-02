package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// A lane is one [worker, provider] pair a job can run on: a worker CLI
// (provider config: backend, home, model) together with one upstream channel.
// An override maps a role to an ordered list of lanes; a job starts on the
// first lane with capacity and fails over down the list when a lane is rate
// limited or its upstream is unavailable, across worker CLIs as well.
type lane struct {
	prov string
	cfg  ProviderConfig
	ch   ChannelConfig // zero Name: the provider has no channels
}

// key names the lane's concurrency pool and cooldown.
func (l lane) key() string {
	if l.ch.Name == "" {
		return l.prov
	}
	return l.ch.poolKey(l.prov)
}

func (l lane) limit() int {
	if l.ch.Name != "" {
		return l.ch.MaxConcurrency
	}
	if l.cfg.MaxConcurrency > 0 {
		return l.cfg.MaxConcurrency
	}
	return 4
}

// Lanes is an override's ordered lane list. Each entry is "provider" (all its
// enabled channels in their order) or "provider/channel". JSON takes a single
// string or an array.
type Lanes []string

func (l *Lanes) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*l = Lanes{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("an override is a provider or a list of lanes")
	}
	*l = many
	return nil
}

func (l Lanes) MarshalJSON() ([]byte, error) {
	if len(l) == 1 {
		return json.Marshal(l[0])
	}
	return json.Marshal([]string(l))
}

// validate checks every entry names a configured provider and channel.
func (l Lanes) validate(providers map[string]ProviderConfig) error {
	if len(l) == 0 {
		return fmt.Errorf("empty lane list")
	}
	for _, spec := range l {
		prov, chName, _ := strings.Cut(spec, "/")
		p, ok := providers[prov]
		if !ok {
			return fmt.Errorf("lane %q: unknown provider %q", spec, prov)
		}
		if chName == "" {
			continue
		}
		found := false
		for _, ch := range p.Channels {
			found = found || ch.Name == chName
		}
		if !found {
			return fmt.Errorf("lane %q: provider %q has no channel %q", spec, prov, chName)
		}
	}
	return nil
}

// expand turns the list into concrete lanes in order, skipping disabled
// channels and repeats.
func (l Lanes) expand(providers map[string]ProviderConfig) []lane {
	var out []lane
	seen := map[string]bool{}
	add := func(x lane) {
		if !seen[x.key()] {
			seen[x.key()] = true
			out = append(out, x)
		}
	}
	for _, spec := range l {
		prov, chName, _ := strings.Cut(spec, "/")
		p := providers[prov]
		if len(p.Channels) == 0 {
			add(lane{prov: prov, cfg: p})
			continue
		}
		for _, ch := range p.activeChannels() {
			if chName == "" || ch.Name == chName {
				add(lane{prov: prov, cfg: p, ch: ch})
			}
		}
	}
	return out
}

// sameWorker keeps the lanes of the worker that owns a resumed thread: the
// lane it last ran on, else the first lane's worker.
func sameWorker(lanes []lane, stickyKey string) []lane {
	prov := lanes[0].prov
	for _, l := range lanes {
		if l.key() == stickyKey {
			prov = l.prov
		}
	}
	var out []lane
	for _, l := range lanes {
		if l.prov == prov {
			out = append(out, l)
		}
	}
	return out
}
