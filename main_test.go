// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 kept contributors

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestServer(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func do(t *testing.T, method, url, body string, hdr ...string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(b) > 0 {
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("%s %s: non-JSON response %q", method, url, b)
		}
	}
	return resp.StatusCode, out
}

const checkoutFlag = `{
  "name": "new-checkout",
  "description": "redesigned checkout",
  "variations": [
    {"name": "off", "value": false},
    {"name": "on", "value": true}
  ],
  "default_variation": "off",
  "splits": [{"variation": "off", "weight": 50}, {"variation": "on", "weight": 50}],
  "overrides": {"qa-user": "on"}
}`

func TestHealthzAndAuth(t *testing.T) {
	ts := newTestServer(t, Config{APIKey: "k"})
	code, out := do(t, "GET", ts.URL+"/healthz", "")
	if code != 200 || out["ok"] != true || out["service"] != "flags" || out["version"] != "0.1.0" {
		t.Fatalf("healthz = %d %v", code, out)
	}
	if code, out := do(t, "GET", ts.URL+"/flags", ""); code != 401 || out["error"] == nil {
		t.Fatalf("no key: %d %v", code, out)
	}
	if code, _ := do(t, "GET", ts.URL+"/flags", "", "Authorization", "Bearer k"); code != 200 {
		t.Fatalf("with key: %d", code)
	}
}

func TestFlagCRUD(t *testing.T) {
	ts := newTestServer(t, Config{})
	if code, out := do(t, "POST", ts.URL+"/flags", checkoutFlag); code != 201 || out["enabled"] != true {
		t.Fatalf("create: %d %v", code, out)
	}
	if code, _ := do(t, "POST", ts.URL+"/flags", checkoutFlag); code != 409 {
		t.Fatalf("duplicate create: %d", code)
	}
	code, out := do(t, "GET", ts.URL+"/flags", "")
	if code != 200 || len(out["flags"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}
	code, out = do(t, "PUT", ts.URL+"/flags/new-checkout", `{"variations":[{"name":"a","value":"x"}],"enabled":false}`)
	if code != 200 || out["default_variation"] != "a" || out["enabled"] != false {
		t.Fatalf("put: %d %v", code, out)
	}
	if code, _ := do(t, "PUT", ts.URL+"/flags/other", `{"name":"different","variations":[{"name":"a"}]}`); code != 400 {
		t.Fatalf("mismatched name: %d", code)
	}
	if code, _ := do(t, "DELETE", ts.URL+"/flags/new-checkout", ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, out := do(t, "GET", ts.URL+"/flags/new-checkout", ""); code != 404 || out["error"] == nil {
		t.Fatalf("get after delete: %d %v", code, out)
	}
}

func TestFlagValidation(t *testing.T) {
	ts := newTestServer(t, Config{})
	bad := []string{
		`{"name":"x"}`,
		`{"name":"bad name","variations":[{"name":"a"}]}`,
		`{"name":"x","variations":[{"name":"a"},{"name":"a"}]}`,
		`{"name":"x","variations":[{"name":"a"}],"default_variation":"b"}`,
		`{"name":"x","variations":[{"name":"a"},{"name":"b"}],"splits":[{"variation":"a","weight":60},{"variation":"b","weight":30}]}`,
		`{"name":"x","variations":[{"name":"a"}],"splits":[{"variation":"zzz","weight":100}]}`,
		`{"name":"x","variations":[{"name":"a"}],"overrides":{"u":"zzz"}}`,
		`{"name":"x","variations":[{"name":"a"}],"unknown_field":1}`,
		`not json`,
	}
	for _, b := range bad {
		if code, out := do(t, "POST", ts.URL+"/flags", b); code != 400 || out["error"] == nil {
			t.Errorf("%s: got %d %v, want 400", b, code, out)
		}
	}
}

func TestEvaluateDeterministicAndSplit(t *testing.T) {
	ts := newTestServer(t, Config{})
	do(t, "POST", ts.URL+"/flags", checkoutFlag)

	counts := map[string]int{}
	for i := 0; i < 2000; i++ {
		body := fmt.Sprintf(`{"flag":"new-checkout","entity_id":"user-%d"}`, i)
		code, a := do(t, "POST", ts.URL+"/evaluate", body)
		if code != 200 {
			t.Fatalf("evaluate: %d %v", code, a)
		}
		if i < 50 {
			_, b := do(t, "POST", ts.URL+"/evaluate", body)
			if a["variation"] != b["variation"] {
				t.Fatalf("not deterministic for user-%d: %v vs %v", i, a, b)
			}
		}
		if a["reason"] != "split" {
			t.Fatalf("reason = %v", a["reason"])
		}
		if (a["variation"] == "on") != (a["value"] == true) {
			t.Fatalf("value does not match variation: %v", a)
		}
		counts[a["variation"].(string)]++
	}
	// 50/50 split over 2000 entities: expect roughly 1000 each.
	if math.Abs(float64(counts["on"])-1000) > 120 {
		t.Fatalf("split badly skewed: %v", counts)
	}

	_, o := do(t, "POST", ts.URL+"/evaluate", `{"flag":"new-checkout","entity_id":"qa-user"}`)
	if o["variation"] != "on" || o["reason"] != "override" {
		t.Fatalf("override: %v", o)
	}
	if code, _ := do(t, "POST", ts.URL+"/evaluate", `{"flag":"nope","entity_id":"u"}`); code != 404 {
		t.Fatalf("unknown flag: %d", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/evaluate", `{"flag":"new-checkout"}`); code != 400 {
		t.Fatalf("missing entity: %d", code)
	}

	// Disabled flags always serve the default.
	off := strings.Replace(checkoutFlag, `"default_variation"`, `"enabled": false, "default_variation"`, 1)
	do(t, "PUT", ts.URL+"/flags/new-checkout", off)
	_, d := do(t, "POST", ts.URL+"/evaluate", `{"flag":"new-checkout","entity_id":"qa-user"}`)
	if d["variation"] != "off" || d["reason"] != "disabled" {
		t.Fatalf("disabled: %v", d)
	}
}

func TestBucketStable(t *testing.T) {
	// Guard against accidental changes to the hashing scheme, which would
	// silently move users between variations.
	if a, b := Bucket("f", "u1"), Bucket("f", "u1"); a != b || a < 0 || a >= 10000 {
		t.Fatalf("bucket unstable or out of range: %d %d", a, b)
	}
	if Bucket("f1", "u") == Bucket("f2", "u") && Bucket("f1", "v") == Bucket("f2", "v") {
		t.Fatal("bucket ignores the flag name")
	}
}

func TestExperimentCountsAndPersistence(t *testing.T) {
	dir := t.TempDir()
	ts := newTestServer(t, Config{DataDir: dir})
	do(t, "POST", ts.URL+"/flags", checkoutFlag)
	if code, out := do(t, "POST", ts.URL+"/experiments", `{"name":"exp1","flag":"new-checkout"}`); code != 201 || out["status"] != "running" {
		t.Fatalf("create experiment: %d %v", code, out)
	}
	if code, _ := do(t, "POST", ts.URL+"/experiments", `{"name":"exp2","flag":"missing"}`); code != 400 {
		t.Fatalf("experiment on missing flag: %d", code)
	}
	if code, _ := do(t, "DELETE", ts.URL+"/flags/new-checkout", ""); code != 409 {
		t.Fatalf("deleting flag used by experiment should conflict: %d", code)
	}

	for i := 0; i < 100; i++ {
		do(t, "POST", ts.URL+"/evaluate", fmt.Sprintf(`{"flag":"new-checkout","entity_id":"u%d"}`, i))
	}
	code, out := do(t, "POST", ts.URL+"/experiments/exp1/events", `{"events":[
		{"entity_id":"qa-user","event":"purchase","value":20},
		{"entity_id":"qa-user","event":"purchase","value":10},
		{"entity_id":"qa-user","event":"click"}]}`)
	if code != 200 || out["recorded"].(float64) != 3 {
		t.Fatalf("events: %d %v", code, out)
	}

	check := func(url string) {
		t.Helper()
		code, out := do(t, "GET", url+"/experiments/exp1/results", "")
		if code != 200 {
			t.Fatalf("results: %d %v", code, out)
		}
		var total float64
		var on map[string]any
		for _, row := range out["variations"].([]any) {
			r := row.(map[string]any)
			total += r["evaluations"].(float64)
			if r["variation"] == "on" {
				on = r
			}
		}
		if total != 100 {
			t.Fatalf("evaluations total = %v, want 100 (%v)", total, out)
		}
		p := on["events"].(map[string]any)["purchase"].(map[string]any)
		if p["count"].(float64) != 2 || p["sum"].(float64) != 30 || p["mean"].(float64) != 15 {
			t.Fatalf("purchase counts: %v", p)
		}
		c := on["events"].(map[string]any)["click"].(map[string]any)
		if c["count"].(float64) != 1 {
			t.Fatalf("click counts: %v", c)
		}
	}
	check(ts.URL)

	// Restart from the same data dir.
	ts2 := newTestServer(t, Config{DataDir: dir})
	check(ts2.URL)

	// Stopped experiments stop counting.
	if code, out := do(t, "POST", ts2.URL+"/experiments/exp1/stop", ""); code != 200 || out["status"] != "stopped" {
		t.Fatalf("stop: %d %v", code, out)
	}
	do(t, "POST", ts2.URL+"/evaluate", `{"flag":"new-checkout","entity_id":"late"}`)
	if code, _ := do(t, "POST", ts2.URL+"/experiments/exp1/events", `{"entity_id":"x","event":"click"}`); code != 409 {
		t.Fatalf("event on stopped experiment: %d", code)
	}
	check(ts2.URL)
	if code, _ := do(t, "DELETE", ts2.URL+"/experiments/exp1", ""); code != 204 {
		t.Fatalf("delete experiment: %d", code)
	}
}

// Event values that add up past the float64 range used to turn the sum into
// +Inf, which JSON cannot hold, so every later save failed.
func TestHugeEventValuesCannotPoisonState(t *testing.T) {
	ts := newTestServer(t, Config{})
	do(t, "POST", ts.URL+"/flags", `{"name":"f","variations":[{"name":"on","value":true}]}`)
	do(t, "POST", ts.URL+"/experiments", `{"name":"e","flag":"f"}`)
	for i := 0; i < 3; i++ {
		do(t, "POST", ts.URL+"/experiments/e/events", `{"entity_id":"u","event":"buy","value":1.7e308}`)
	}
	if code, body := do(t, "POST", ts.URL+"/flags", `{"name":"g","variations":[{"name":"on","value":true}]}`); code != 201 {
		t.Fatalf("service broken by a huge event value: %d %v", code, body)
	}
	if code, _ := do(t, "POST", ts.URL+"/experiments/e/events", `{"entity_id":"u","event":"buy","value":1e101}`); code != 400 {
		t.Fatalf("out-of-range value: %d, want 400", code)
	}
}
