package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/baibeicha/trectacore"
)

func newGroupEditModal(
	isNew bool,
	ob trectacore.OutboundConfig,
	availableOutbounds []trectacore.OutboundConfig,
	subNames []string,
	onSave func(trectacore.OutboundConfig) error,
) *formModal {
	title := " Edit Proxy Group "
	if isNew {
		title = " Add Proxy Group "
	}

	strategies := []string{
		"select",
		"url-test",
		"fallback",
		"least-latency",
		"round-robin",
		"consistent-hash",
	}

	var pool trectacore.PoolConfig
	if ob.Pool != nil {
		pool = *ob.Pool
	}
	strat := strings.TrimSpace(pool.Strategy)
	if strat == "" {
		strat = strategies[0]
	}
	if !slices.Contains(strategies, strat) {
		strategies = append(strategies, strat)
	}

	selectedOptions := []string{""}
	addSelectedOpt := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || name == ob.Name || slices.Contains(selectedOptions, name) {
			return
		}
		selectedOptions = append(selectedOptions, name)
	}
	if pool.Selected != "" {
		addSelectedOpt(pool.Selected)
	}
	for _, m := range pool.Members {
		addSelectedOpt(m)
	}
	for _, av := range availableOutbounds {
		addSelectedOpt(av.Name)
	}

	var filter trectacore.GroupFilterConfig
	if pool.Filter != nil {
		filter = *pool.Filter
	}

	subHint := "e.g. sub-1, sub-2"
	if len(subNames) > 0 {
		subHint = "available: " + strings.Join(subNames, ", ")
	}

	intervalStr := ""
	if pool.Interval > 0 {
		intervalStr = pool.Interval.String()
	}
	toleranceStr := ""
	if pool.Tolerance > 0 {
		toleranceStr = strconv.FormatInt(pool.Tolerance, 10)
	}
	cooldownStr := ""
	if pool.Cooldown > 0 {
		cooldownStr = pool.Cooldown.String()
	}
	failThreshStr := ""
	if pool.FailThreshold > 0 {
		failThreshStr = strconv.Itoa(pool.FailThreshold)
	}

	fields := []formField{
		{key: "name", label: "Name", kind: fieldText, value: ob.Name, hint: "e.g. auto-best, streaming-group"},
		{key: "strategy", label: "Strategy", kind: fieldSelect, value: strat, options: strategies},
		{key: "selected", label: "Selected", kind: fieldSelect, value: pool.Selected, options: selectedOptions},
		{key: "members", label: "Members", kind: fieldText, value: strings.Join(pool.Members, ", "), hint: "CSV explicit member outbound names"},
		{key: "sub_names", label: "SubNames", kind: fieldText, value: strings.Join(filter.SubNames, ", "), hint: subHint},
		{key: "include_regex", label: "IncludeRegex", kind: fieldText, value: filter.IncludeRegex, hint: "e.g. (?i)(US|SG|JP)"},
		{key: "exclude_regex", label: "ExcludeRegex", kind: fieldText, value: filter.ExcludeRegex, hint: "e.g. (?i)(expired|info)"},
		{key: "types", label: "Types", kind: fieldText, value: strings.Join(filter.Types, ", "), hint: "e.g. vless, trojan, wireguard"},
		{key: "url", label: "TestURL", kind: fieldText, value: pool.URL, hint: "e.g. https://www.gstatic.com/generate_204"},
		{key: "interval", label: "Interval", kind: fieldText, value: intervalStr, hint: "e.g. 5m, 0"},
		{key: "tolerance", label: "Tolerance(ms)", kind: fieldText, value: toleranceStr, hint: "e.g. 50"},
		{key: "hide_dead", label: "HideDead", kind: fieldBool, boolVal: pool.HideDead},
		{key: "cooldown", label: "Cooldown", kind: fieldText, value: cooldownStr, hint: "e.g. 30s, 0"},
		{key: "fail_threshold", label: "FailThreshold", kind: fieldText, value: failThreshStr, hint: "e.g. 3"},
	}

	return newFormModal(title, fields, func(vals map[string]formField) error {
		name := strings.TrimSpace(vals["name"].value)
		if name == "" {
			return fmt.Errorf("group name is required")
		}

		incRegex := strings.TrimSpace(vals["include_regex"].value)
		if incRegex != "" {
			if _, err := regexp.Compile(incRegex); err != nil {
				return fmt.Errorf("invalid include_regex: %w", err)
			}
		}
		excRegex := strings.TrimSpace(vals["exclude_regex"].value)
		if excRegex != "" {
			if _, err := regexp.Compile(excRegex); err != nil {
				return fmt.Errorf("invalid exclude_regex: %w", err)
			}
		}

		interval, err := parseGroupDuration(vals["interval"].value, "interval")
		if err != nil {
			return err
		}
		cooldown, err := parseGroupDuration(vals["cooldown"].value, "cooldown")
		if err != nil {
			return err
		}

		var tolerance int64
		if raw := strings.TrimSpace(vals["tolerance"].value); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || v < 0 {
				return fmt.Errorf("invalid tolerance %q (expected non-negative ms)", raw)
			}
			tolerance = v
		}

		var failThreshold int
		if raw := strings.TrimSpace(vals["fail_threshold"].value); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				return fmt.Errorf("invalid fail_threshold %q (expected non-negative int)", raw)
			}
			failThreshold = v
		}

		subFilter := splitCSV(vals["sub_names"].value)
		typeFilter := splitCSV(vals["types"].value)
		var groupFilter *trectacore.GroupFilterConfig
		if len(subFilter) > 0 || incRegex != "" || excRegex != "" || len(typeFilter) > 0 {
			groupFilter = &trectacore.GroupFilterConfig{
				SubNames:     subFilter,
				IncludeRegex: incRegex,
				ExcludeRegex: excRegex,
				Types:        typeFilter,
			}
		}

		nextPool := pool
		nextPool.Strategy = strings.TrimSpace(vals["strategy"].value)
		nextPool.Selected = strings.TrimSpace(vals["selected"].value)
		nextPool.Members = splitCSV(vals["members"].value)
		nextPool.Filter = groupFilter
		nextPool.URL = strings.TrimSpace(vals["url"].value)
		nextPool.Interval = interval
		nextPool.Tolerance = tolerance
		nextPool.HideDead = vals["hide_dead"].boolVal
		nextPool.Cooldown = cooldown
		nextPool.FailThreshold = failThreshold

		next := trectacore.OutboundConfig{
			Name: name,
			Type: "pool",
			Pool: &nextPool,
		}
		if onSave != nil {
			return onSave(next)
		}
		return nil
	})
}

func parseGroupDuration(raw, field string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid %s %q (e.g. 5m, 30s, 0)", field, trimmed)
	}
	return d, nil
}
