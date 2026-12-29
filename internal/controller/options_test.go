package controller

import (
	"testing"
	"time"

	"kube-hibernate/internal/policy"
)

func TestParseOptions(t *testing.T) {
	o, err := ParseOptions(map[string]string{"mode": "swap", "gpuBudgetMiB": "123", "minHot": "7s", "popularRate": "1.5"})
	if err != nil || o.Policy.Mode != policy.ModeSwap || o.Policy.GPUBudgetMiB != 123 || o.Policy.MinHot != 7*time.Second || o.Policy.PopularRate != 1.5 {
		t.Fatalf("%+v %v", o, err)
	}
	for _, bad := range []map[string]string{{"mode": "x"}, {"gpuBudget": "1"}, {"gpuBudgetMiB": "-1"}, {"minHot": "soon"}} {
		if _, err := ParseOptions(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}
