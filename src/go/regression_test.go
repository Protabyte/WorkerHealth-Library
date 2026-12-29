package workerhealth

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// Runs ../../fixtures/regression-cases.json. Its checks that no case can express
// are the ordinary tests TestClockIsReadUnderTheLock, TestGroupClock,
// TestForget and TestSeeds.

func TestRegressionCases(t *testing.T) {
	data, err := os.ReadFile("../../fixtures/regression-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f caseFile
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		t.Fatal(err)
	}
	checks, values := 0, 0
	for _, c := range f.Cases {
		checks += len(c.Checks)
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
	if len(f.Cases) != 8 || checks != 18 || values != 184 {
		t.Errorf("%d cases, %d checks, %d values; want 8, 18 and 184", len(f.Cases), checks, values)
	}
}
