// Package catalog filters native choices through the SDK's execution vocabulary.
package catalog

import (
	"maps"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/provider"
)

func Build(name string, rows []provider.Model) provider.Catalog {
	out := provider.Catalog{}
	seen := map[string]bool{}
	for _, m := range rows {
		if strings.TrimSpace(m.ID) == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		m.Provider = name
		if m.Name == "" {
			m.Name = m.ID
		}
		r := &m.Capabilities.Reasoning
		if r.Levels != nil {
			levels := []provider.Reasoning{}
			for _, v := range r.Levels {
				switch v {
				case provider.ReasoningLow, provider.ReasoningMedium, provider.ReasoningHigh, provider.ReasoningXHigh, provider.ReasoningMax:
					if !slices.Contains(levels, v) {
						levels = append(levels, v)
					}
				}
			}
			r.Levels = levels
			if r.Supported == nil {
				r.Supported = new(len(levels) > 0)
			}
		}
		if r.Supported != nil && !*r.Supported {
			r.Levels = []provider.Reasoning{}
		}
		if !slices.Contains(r.Levels, r.Default) {
			r.Default = ""
		}
		speed := &m.Capabilities.Speed
		if !slices.Contains(speed.Modes, speed.Default) {
			speed.Default = ""
		}
		out = append(out, m)
	}
	return out
}

func Clone(c provider.Catalog) provider.Catalog {
	out := slices.Clone(c)
	for i := range out {
		x := &out[i].Capabilities
		x.Reasoning.Levels = slices.Clone(x.Reasoning.Levels)
		x.Speed.Modes = slices.Clone(x.Speed.Modes)
		x.Speed.Descriptions = maps.Clone(x.Speed.Descriptions)
		for _, p := range []**bool{&x.Reasoning.Supported, &x.Persistent.Supported, &x.Output.SupportsVerbosity} {
			if *p != nil {
				*p = new(**p)
			}
		}
	}
	return out
}
