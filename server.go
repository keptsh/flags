// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 kept contributors

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// maxValue bounds what callers can send. Squares and sums of larger numbers
// can overflow to Inf, which JSON cannot store, and would block every save.
const maxValue = 1e100

// EventCount aggregates one event type for one variation.
type EventCount struct {
	Count int64   `json:"count"`
	Sum   float64 `json:"sum"`
}

// VariationCounts holds what an experiment saw for one variation.
type VariationCounts struct {
	Evaluations int64                  `json:"evaluations"`
	Events      map[string]*EventCount `json:"events"`
}

// Experiment counts evaluations and events per variation of one flag.
type Experiment struct {
	Name        string                      `json:"name"`
	Flag        string                      `json:"flag"`
	Description string                      `json:"description,omitempty"`
	Status      string                      `json:"status"`
	Counts      map[string]*VariationCounts `json:"counts"`
	CreatedAt   time.Time                   `json:"created_at"`
}

type state struct {
	Flags       map[string]*Flag       `json:"flags"`
	Experiments map[string]*Experiment `json:"experiments"`
}

// Server holds flags and experiments, persisted to $KEPT_DATA/flags.json.
type Server struct {
	cfg  Config
	mu   sync.Mutex
	st   state
	path string
}

// NewServer loads saved state from cfg.DataDir.
func NewServer(cfg Config) (*Server, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, path: filepath.Join(cfg.DataDir, "flags.json")}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(b, &s.st); err != nil {
			return nil, fmt.Errorf("reading %s: %w", s.path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if s.st.Flags == nil {
		s.st.Flags = map[string]*Flag{}
	}
	if s.st.Experiments == nil {
		s.st.Experiments = map[string]*Experiment{}
	}
	return s, nil
}

// save writes state atomically. Caller holds s.mu.
func (s *Server) save() error {
	b, err := json.MarshalIndent(&s.st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Handler returns the HTTP handler with auth applied.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": serviceName, "version": version})
	})
	mux.HandleFunc("GET /flags", s.listFlags)
	mux.HandleFunc("POST /flags", s.createFlag)
	mux.HandleFunc("GET /flags/{name}", s.getFlag)
	mux.HandleFunc("PUT /flags/{name}", s.putFlag)
	mux.HandleFunc("DELETE /flags/{name}", s.deleteFlag)
	mux.HandleFunc("POST /evaluate", s.evaluate)
	mux.HandleFunc("GET /experiments", s.listExperiments)
	mux.HandleFunc("POST /experiments", s.createExperiment)
	mux.HandleFunc("GET /experiments/{name}", s.getExperiment)
	mux.HandleFunc("DELETE /experiments/{name}", s.deleteExperiment)
	mux.HandleFunc("POST /experiments/{name}/start", s.setStatus("running"))
	mux.HandleFunc("POST /experiments/{name}/stop", s.setStatus("stopped"))
	mux.HandleFunc("POST /experiments/{name}/events", s.recordEvents)
	mux.HandleFunc("GET /experiments/{name}/results", s.results)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	return requireKey(s.cfg.APIKey, mux)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON body: %v", err)
	}
	return nil
}

// ---- flags ----

func (s *Server) listFlags(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := make([]*Flag, 0, len(s.st.Flags))
	for _, f := range s.st.Flags {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"flags": out})
	s.mu.Unlock()
}

func (s *Server) createFlag(w http.ResponseWriter, r *http.Request) {
	var f Flag
	if err := decode(r, &f); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := f.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.Flags[f.Name]; ok {
		writeError(w, http.StatusConflict, "flag already exists")
		return
	}
	now := time.Now().UTC()
	f.CreatedAt, f.UpdatedAt = now, now
	s.st.Flags[f.Name] = &f
	if err := s.save(); err != nil {
		writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, &f)
}

func (s *Server) getFlag(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.st.Flags[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "flag not found")
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) putFlag(w http.ResponseWriter, r *http.Request) {
	var f Flag
	if err := decode(r, &f); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	name := r.PathValue("name")
	if f.Name != "" && f.Name != name {
		writeError(w, http.StatusBadRequest, "name in body does not match path")
		return
	}
	f.Name = name
	if err := f.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	status := http.StatusOK
	if old, ok := s.st.Flags[name]; ok {
		f.CreatedAt = old.CreatedAt
	} else {
		f.CreatedAt = now
		status = http.StatusCreated
	}
	f.UpdatedAt = now
	s.st.Flags[name] = &f
	if err := s.save(); err != nil {
		writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
		return
	}
	writeJSON(w, status, &f)
}

func (s *Server) deleteFlag(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.Flags[name]; !ok {
		writeError(w, http.StatusNotFound, "flag not found")
		return
	}
	for _, e := range s.st.Experiments {
		if e.Flag == name {
			writeError(w, http.StatusConflict, fmt.Sprintf("experiment %q uses this flag; delete it first", e.Name))
			return
		}
	}
	delete(s.st.Flags, name)
	if err := s.save(); err != nil {
		writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type evalRequest struct {
	Flag     string `json:"flag"`
	EntityID string `json:"entity_id"`
}

func (s *Server) evaluate(w http.ResponseWriter, r *http.Request) {
	var in evalRequest
	if err := decode(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.Flag == "" || in.EntityID == "" {
		writeError(w, http.StatusBadRequest, "flag and entity_id are required")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.st.Flags[in.Flag]
	if !ok {
		writeError(w, http.StatusNotFound, "flag not found")
		return
	}
	res := f.Evaluate(in.EntityID)
	counted := false
	for _, e := range s.st.Experiments {
		if e.Flag == f.Name && e.Status == "running" {
			e.counts(res.Variation).Evaluations++
			counted = true
		}
	}
	if counted {
		if err := s.save(); err != nil {
			writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// ---- experiments ----

func (e *Experiment) counts(variation string) *VariationCounts {
	if e.Counts == nil {
		e.Counts = map[string]*VariationCounts{}
	}
	c, ok := e.Counts[variation]
	if !ok {
		c = &VariationCounts{Events: map[string]*EventCount{}}
		e.Counts[variation] = c
	}
	if c.Events == nil {
		c.Events = map[string]*EventCount{}
	}
	return c
}

func (s *Server) listExperiments(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := make([]*Experiment, 0, len(s.st.Experiments))
	for _, e := range s.st.Experiments {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"experiments": out})
	s.mu.Unlock()
}

type experimentRequest struct {
	Name        string `json:"name"`
	Flag        string `json:"flag"`
	Description string `json:"description"`
}

func (s *Server) createExperiment(w http.ResponseWriter, r *http.Request) {
	var in experimentRequest
	if err := decode(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !nameRE.MatchString(in.Name) {
		writeError(w, http.StatusBadRequest, "name must match [A-Za-z0-9._-]{1,128}")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.Flags[in.Flag]; !ok {
		writeError(w, http.StatusBadRequest, "flag not found")
		return
	}
	if _, ok := s.st.Experiments[in.Name]; ok {
		writeError(w, http.StatusConflict, "experiment already exists")
		return
	}
	e := &Experiment{
		Name: in.Name, Flag: in.Flag, Description: in.Description, Status: "running",
		Counts: map[string]*VariationCounts{}, CreatedAt: time.Now().UTC(),
	}
	s.st.Experiments[e.Name] = e
	if err := s.save(); err != nil {
		writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

func (s *Server) getExperiment(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.st.Experiments[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "experiment not found")
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) deleteExperiment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.Experiments[name]; !ok {
		writeError(w, http.StatusNotFound, "experiment not found")
		return
	}
	delete(s.st.Experiments, name)
	if err := s.save(); err != nil {
		writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setStatus(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		e, ok := s.st.Experiments[r.PathValue("name")]
		if !ok {
			writeError(w, http.StatusNotFound, "experiment not found")
			return
		}
		e.Status = status
		if err := s.save(); err != nil {
			writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, e)
	}
}

// Event is one outcome reported for an entity.
type Event struct {
	EntityID string   `json:"entity_id"`
	Event    string   `json:"event"`
	Value    *float64 `json:"value,omitempty"`
}

type eventsBody struct {
	EntityID string   `json:"entity_id"`
	Event    string   `json:"event"`
	Value    *float64 `json:"value,omitempty"`
	Events   []Event  `json:"events"`
}

func (s *Server) recordEvents(w http.ResponseWriter, r *http.Request) {
	var in eventsBody
	if err := decode(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	evs := in.Events
	if in.EntityID != "" || in.Event != "" {
		evs = append([]Event{{EntityID: in.EntityID, Event: in.Event, Value: in.Value}}, evs...)
	}
	if len(evs) == 0 {
		writeError(w, http.StatusBadRequest, `send {"entity_id", "event", "value"?} or {"events": [...]}`)
		return
	}
	for i, ev := range evs {
		if ev.EntityID == "" || !nameRE.MatchString(ev.Event) {
			badRequest(w, fmt.Sprintf("event %d: entity_id is required and event must match [A-Za-z0-9._-]{1,128}", i))
			return
		}
		if ev.Value != nil && (math.IsNaN(*ev.Value) || math.Abs(*ev.Value) > maxValue) {
			badRequest(w, fmt.Sprintf("event %d: value must be between -1e100 and 1e100", i))
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.st.Experiments[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "experiment not found")
		return
	}
	if e.Status != "running" {
		writeError(w, http.StatusConflict, "experiment is stopped")
		return
	}
	f, ok := s.st.Flags[e.Flag]
	if !ok {
		writeError(w, http.StatusConflict, "experiment's flag no longer exists")
		return
	}
	for _, ev := range evs {
		v := f.Evaluate(ev.EntityID).Variation
		c := e.counts(v)
		ec, ok := c.Events[ev.Event]
		if !ok {
			ec = &EventCount{}
			c.Events[ev.Event] = ec
		}
		ec.Count++
		if ev.Value != nil {
			ec.Sum += *ev.Value
		} else {
			ec.Sum++
		}
	}
	if err := s.save(); err != nil {
		writeError(w, http.StatusInternalServerError, "saving: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"recorded": len(evs)})
}

func badRequest(w http.ResponseWriter, msg string) { writeError(w, http.StatusBadRequest, msg) }

// VariationResult is one row of experiment results.
type VariationResult struct {
	Variation   string                    `json:"variation"`
	Evaluations int64                     `json:"evaluations"`
	Events      map[string]map[string]any `json:"events"`
}

func (s *Server) results(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.st.Experiments[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "experiment not found")
		return
	}
	// The flag's own variations first, then any it no longer has, by name.
	var names, removed []string
	if f, ok := s.st.Flags[e.Flag]; ok {
		for _, v := range f.Variations {
			names = append(names, v.Name)
		}
	}
	for n := range e.Counts {
		found := false
		for _, m := range names {
			found = found || m == n
		}
		if !found {
			removed = append(removed, n)
		}
	}
	sort.Strings(removed)
	names = append(names, removed...)
	rows := make([]VariationResult, 0, len(names))
	for _, n := range names {
		row := VariationResult{Variation: n, Events: map[string]map[string]any{}}
		if c, ok := e.Counts[n]; ok {
			row.Evaluations = c.Evaluations
			for ev, ec := range c.Events {
				row.Events[ev] = map[string]any{"count": ec.Count, "sum": ec.Sum, "mean": ec.Sum / float64(ec.Count)}
			}
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"experiment": e.Name, "flag": e.Flag, "status": e.Status, "variations": rows,
	})
}
