package controller

import (
	"fmt"
	"sort"
	"strconv"
	"time"

	"kube-hibernate/internal/policy"
	"kube-hibernate/internal/tier"
)

// DefaultOptions are used for every key that the ConfigMap leaves out.
func DefaultOptions() tier.Options {
	return tier.Options{
		Policy: policy.Config{Mode: policy.ModeTiered, GPUBudgetMiB: 4800, RAMBudgetMiB: 8000,
			MinHot: 5 * time.Second, MaxStarts: 1, PopularRate: 0, PopularFactor: 2},
		RateWindow: time.Minute, MaxQueue: 200,
	}
}

// ParseOptions reads the ConfigMap. Unknown keys and bad values are errors, so typos are noticed.
func ParseOptions(data map[string]string) (tier.Options, error) {
	o := DefaultOptions()
	num := func(p *int) func(string) error {
		return func(s string) (err error) {
			if *p, err = strconv.Atoi(s); err == nil && *p < 0 {
				err = fmt.Errorf("must not be negative")
			}
			return err
		}
	}
	dur := func(p *time.Duration) func(string) error {
		return func(s string) (err error) { *p, err = time.ParseDuration(s); return err }
	}
	flt := func(p *float64) func(string) error {
		return func(s string) (err error) { *p, err = strconv.ParseFloat(s, 64); return err }
	}
	set := map[string]func(string) error{
		"mode": func(s string) error {
			switch m := policy.Mode(s); m {
			case policy.ModeTiered, policy.ModeScaleToZero, policy.ModeSwap, policy.ModeAlwaysOn:
				o.Policy.Mode = m
				return nil
			}
			return fmt.Errorf("unknown mode")
		},
		"gpuBudgetMiB":        num(&o.Policy.GPUBudgetMiB),
		"ramBudgetMiB":        num(&o.Policy.RAMBudgetMiB),
		"maxConcurrentStarts": num(&o.Policy.MaxStarts),
		"maxQueue":            num(&o.MaxQueue),
		"minHot":              dur(&o.Policy.MinHot),
		"rateWindow":          dur(&o.RateWindow),
		"popularRate":         flt(&o.Policy.PopularRate),
		"popularFactor":       flt(&o.Policy.PopularFactor),
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f, ok := set[k]
		if !ok {
			return o, fmt.Errorf("unknown key %q", k)
		}
		if err := f(data[k]); err != nil {
			return o, fmt.Errorf("%s=%q: %w", k, data[k], err)
		}
	}
	return o, nil
}
