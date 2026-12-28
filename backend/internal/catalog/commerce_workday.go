package catalog

import (
	"maps"
	"slices"
	"time"
)

// WorkdayWindow is an absolute price schedule, Monday to Friday in Shanghai.
// Multiplier is descriptive. Applying it again would double-charge customers.
type WorkdayWindow struct {
	Start      string            `json:"start"`
	End        string            `json:"end"`
	Multiplier string            `json:"multiplier,omitempty"`
	Rates      map[string]string `json:"rates"`
}
type PublicWorkdayWindow struct {
	Start      string `json:"start"`
	End        string `json:"end"`
	Multiplier string `json:"multiplier,omitempty"`
	AmountATG  string `json:"amount_atg"`
}

func validateWorkdayWindows(rule PriceRule, units map[string]string) error {
	if len(rule.WorkdayWindows) == 0 {
		return nil
	}
	if len(rule.WorkdayWindows) > 8 || len(rule.ContextTiers) > 0 {
		return ErrInvalidInput
	}
	previous := "00:00"
	for _, win := range rule.WorkdayWindows {
		if len(win.Start) != 5 || len(win.End) != 5 || win.Start < previous || win.End <= win.Start || len(win.Rates) == 0 {
			return ErrInvalidInput
		}
		if _, e := time.Parse("15:04", win.Start); e != nil {
			return ErrInvalidInput
		}
		if _, e := time.Parse("15:04", win.End); e != nil && win.End != "24:00" {
			return ErrInvalidInput
		}
		if win.Multiplier != "" {
			if f, e := PriceDecimal(win.Multiplier); e != nil || f.Sign() <= 0 {
				return ErrInvalidInput
			}
		}
		for k, r := range win.Rates {
			if _, e := PriceDecimal(r); e != nil || units[k] != "token" {
				return ErrInvalidInput
			}
		}
		previous = win.End
	}
	return nil
}

func cloneWorkdayWindows(windows []WorkdayWindow) []WorkdayWindow {
	copy := slices.Clone(windows)
	for i := range copy {
		copy[i].Rates = maps.Clone(copy[i].Rates)
	}
	return copy
}

var shanghai = time.FixedZone("Asia/Shanghai", 8*60*60)

// Pin one rate book at admission. Even a redelivery or a recovery after a
// weekend uses those same components, without consulting wall time again.
func (p ResolvedPrice) pinWindow() ResolvedPrice {
	if len(p.WorkdayWindows) == 0 {
		return p
	}
	windows := p.WorkdayWindows
	p.WorkdayWindows = nil
	local := p.AcceptedAt.In(shanghai)
	if local.Weekday() == time.Saturday || local.Weekday() == time.Sunday {
		return p
	}
	clock := local.Format("15:04")
	for _, win := range windows {
		if win.Start <= clock && clock < win.End {
			p.AppliedWindow = win.Start + "-" + win.End
			return p.withContextRates(win.Rates)
		}
	}
	return p
}
