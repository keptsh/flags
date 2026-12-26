// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 kept contributors

package main

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"regexp"
	"time"
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// Variation is one possible value of a flag.
type Variation struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

// Split sends Weight percent of entities to Variation.
type Split struct {
	Variation string  `json:"variation"`
	Weight    float64 `json:"weight"`
}

// Flag is a feature flag with variations and a traffic split.
type Flag struct {
	Name             string            `json:"name"`
	Description      string            `json:"description,omitempty"`
	Enabled          *bool             `json:"enabled"`
	Variations       []Variation       `json:"variations"`
	DefaultVariation string            `json:"default_variation"`
	Splits           []Split           `json:"splits,omitempty"`
	Overrides        map[string]string `json:"overrides,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// IsEnabled reports whether the flag is on (flags default to enabled).
func (f *Flag) IsEnabled() bool { return f.Enabled == nil || *f.Enabled }

func (f *Flag) variation(name string) (Variation, bool) {
	for _, v := range f.Variations {
		if v.Name == name {
			return v, true
		}
	}
	return Variation{}, false
}

// Validate checks the flag and fills defaults.
func (f *Flag) Validate() error {
	if !nameRE.MatchString(f.Name) {
		return fmt.Errorf("name must match [A-Za-z0-9._-]{1,128}")
	}
	if len(f.Variations) == 0 {
		return fmt.Errorf("at least one variation is required")
	}
	if f.Enabled == nil {
		on := true
		f.Enabled = &on
	}
	seen := map[string]bool{}
	for i := range f.Variations {
		v := &f.Variations[i]
		if !nameRE.MatchString(v.Name) {
			return fmt.Errorf("variation %d: name must match [A-Za-z0-9._-]{1,128}", i)
		}
		if seen[v.Name] {
			return fmt.Errorf("duplicate variation %q", v.Name)
		}
		seen[v.Name] = true
		if len(v.Value) == 0 {
			v.Value = json.RawMessage("null")
		}
	}
	if f.DefaultVariation == "" {
		f.DefaultVariation = f.Variations[0].Name
	}
	if !seen[f.DefaultVariation] {
		return fmt.Errorf("default_variation %q is not a variation", f.DefaultVariation)
	}
	if len(f.Splits) > 0 {
		total := 0.0
		for _, s := range f.Splits {
			if !seen[s.Variation] {
				return fmt.Errorf("split references unknown variation %q", s.Variation)
			}
			if s.Weight < 0 || math.IsNaN(s.Weight) || math.IsInf(s.Weight, 0) {
				return fmt.Errorf("split weight for %q must be >= 0", s.Variation)
			}
			total += s.Weight
		}
		if math.Abs(total-100) > 1e-6 {
			return fmt.Errorf("split weights must add up to 100, got %g", total)
		}
	}
	for entity, v := range f.Overrides {
		if entity == "" {
			return fmt.Errorf("override entity id must not be empty")
		}
		if !seen[v] {
			return fmt.Errorf("override for %q references unknown variation %q", entity, v)
		}
	}
	return nil
}

// Bucket maps an entity deterministically to [0, 10000) for a given flag.
// It is FNV-1a 64 of "<flag>/<entity>" so the same entity can land in
// different buckets for different flags.
func Bucket(flag, entity string) int {
	h := fnv.New64a()
	_, _ = h.Write([]byte(flag))
	_, _ = h.Write([]byte{'/'})
	_, _ = h.Write([]byte(entity))
	return int(h.Sum64() % 10000)
}

// Result is the outcome of evaluating a flag for an entity.
type Result struct {
	Flag      string          `json:"flag"`
	EntityID  string          `json:"entity_id"`
	Variation string          `json:"variation"`
	Value     json.RawMessage `json:"value"`
	Reason    string          `json:"reason"`
}

// Evaluate picks the variation for entity: override, then split, then default.
func (f *Flag) Evaluate(entity string) Result {
	pick := func(name, reason string) Result {
		v, _ := f.variation(name)
		return Result{Flag: f.Name, EntityID: entity, Variation: name, Value: v.Value, Reason: reason}
	}
	if !f.IsEnabled() {
		return pick(f.DefaultVariation, "disabled")
	}
	if v, ok := f.Overrides[entity]; ok {
		return pick(v, "override")
	}
	if len(f.Splits) == 0 {
		return pick(f.DefaultVariation, "default")
	}
	b := float64(Bucket(f.Name, entity))
	cum := 0.0
	for _, s := range f.Splits {
		cum += s.Weight * 100
		if b < cum {
			return pick(s.Variation, "split")
		}
	}
	// Only reachable through float rounding at the very top of the range:
	// use the last split that actually has weight.
	for i := len(f.Splits) - 1; i >= 0; i-- {
		if f.Splits[i].Weight > 0 {
			return pick(f.Splits[i].Variation, "split")
		}
	}
	return pick(f.DefaultVariation, "default")
}
