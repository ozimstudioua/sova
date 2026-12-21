package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDoctorInput(t *testing.T) {
	for _, raw := range []string{`{"name":"mysql","engine":"mysql"}`, `{"name":"shop;drop","engine":"mysql"}`, `{"name":"shop","engine":"sqlite"}`, `{"name":"shop","engine":"pgsql","sql":"SELECT 1"}`} {
		if _, err := handleDBDoctor(t.Context(), json.RawMessage(raw)); err == nil || strings.Contains(err.Error(), "unavailable") {
			t.Fatal(raw, err)
		}
	}
}
func TestDoctorSample(t *testing.T) {
	for _, engine := range []string{"pgsql", "mysql"} {
		for _, admin := range []bool{true, false} {
			count := 0
			exec := func(_ context.Context, q string) (string, error) {
				count++
				if !strings.Contains(q, "shop") || strings.Contains(q, "SELECT *") {
					t.Fatal(q)
				}
				switch count {
				case 1:
					return "{\"kind\":\"summary\",\"history\":1}\n{\"kind\":\"table\",\"name\":\"\\\"abc\"}\n", nil
				case 2:
					return "", errors.New("no history")
				default:
					return "{\"name\":\"shop\",\"active\":4}\n", nil
				}
			}
			sample, err := doctorSample(t.Context(), DoctorParams{engine, "shop", admin}, exec, exec)
			if err != nil || len(sample.Rows) != 2 || sample.History || (sample.Load["shop"] == 4) != admin || (count == 3) != admin {
				t.Fatal(sample, count, err)
			}
		}
	}
}
