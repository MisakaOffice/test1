package linuximage

import "fmt"

type LayerMode string

const (
	Restore LayerMode = "restore"
	Persist LayerMode = "persist"
)

func validateLayer(instance string, mode LayerMode) error {
	if (instance != "alpha" && instance != "beta") || (mode != Restore && mode != Persist) {
		return fmt.Errorf("invalid layer selection: instance=%q mode=%q", instance, mode)
	}
	return nil
}

func bootTrace(overrides map[string]LayerMode) ([]Boot, error) {
	modes := map[string]LayerMode{"alpha": Restore, "beta": Persist}
	for instance, mode := range overrides {
		if err := validateLayer(instance, mode); err != nil {
			return nil, err
		}
		modes[instance] = mode
	}
	stored := map[string]string{"alpha": "missing", "beta": "missing"}
	var trace []Boot
	for _, suffix := range []string{"one", "policy-1", "policy-2", "two"} {
		for _, instance := range []string{"alpha", "beta"} {
			mode := modes[instance]
			if suffix == "one" || suffix == "two" {
				mode = Persist
			}
			step := Boot{Instance: instance, Mode: mode, Previous: "missing", Written: instance + "-" + suffix}
			if mode == Persist {
				step.Previous, stored[instance] = stored[instance], step.Written
			}
			trace = append(trace, step)
		}
	}
	return trace, nil
}
