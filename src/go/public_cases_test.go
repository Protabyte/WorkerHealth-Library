package workerhealth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// Runs the public cases of ../../fixtures/cases.json. Expected answers come from
// that file alone. The runner is in cases_test.go.

// What the file holds for contract 0.2-draft. A change in the file must show
// here, or the test fails.
const (
	caseCount  = 114 // WH-C-001 to WH-C-114
	checkCount = 276
	valueCount = 1173 // expected values compared
)

func loadCases(t *testing.T) caseFile {
	t.Helper()
	data, err := os.ReadFile("../../fixtures/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f caseFile
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) != caseCount {
		t.Fatalf("%d cases, want %d", len(f.Cases), caseCount)
	}
	seen := map[string]bool{}
	for _, c := range f.Cases {
		seen[c.ID] = true
		for _, k := range c.Checks {
			if (len(k.Expect) == 0) == (len(k.Group) == 0) {
				t.Fatalf("%s at %v: a check needs either expect or group", c.ID, k.At)
			}
		}
		if len(c.Checks) == 0 {
			t.Fatalf("%s has no check", c.ID)
		}
	}
	for _, c := range f.Cases {
		for i := range c.Checks {
			c.Checks[i].index = i
		}
	}
	for i := 1; i <= caseCount; i++ {
		if id := fmt.Sprintf("WH-C-%03d", i); !seen[id] {
			t.Fatalf("%s is missing", id)
		}
	}
	return f
}

func TestPublicCases(t *testing.T) {
	f := loadCases(t)
	checked, values := 0, 0
	for _, c := range f.Cases {
		checked += len(c.Checks)
		for _, k := range c.Checks {
			values += len(k.Expect) + len(k.Group)
		}
		t.Run(c.ID, func(t *testing.T) {
			for _, w := range run(t, f, c, c.Checks, nil) {
				t.Error(w)
			}
			for _, k := range c.Checks { // each check alone (WH-TIME-04)
				for _, w := range run(t, f, c, []check{k}, nil) {
					t.Error("alone, " + w)
				}
			}
		})
	}
	if checked != checkCount || values != valueCount {
		t.Errorf("%d checks with %d values; want %d and %d", checked, values, checkCount, valueCount)
	}
	t.Logf("cases run: %d; checks run: %d; values compared: %d; skipped: none", len(f.Cases), checked, values)
}
