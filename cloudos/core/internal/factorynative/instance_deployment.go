package factorynative

import "context"

type InstanceDeployment struct {
	SchemaVersion int    `json:"schemaVersion"`
	InstanceID    string `json:"instanceId"`
	FirmwareEntry string `json:"firmwareEntry"`
	Status        string `json:"status"`
}

func installInstanceBoot(ctx context.Context, preflight, reserve, deploy, verify func() error, register func() (bootEntry, error)) (bootEntry, error) {
	for _, step := range []func() error{preflight, reserve, deploy, verify} {
		if err := ctx.Err(); err != nil {
			return bootEntry{}, err
		}
		if err := step(); err != nil {
			return bootEntry{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return bootEntry{}, err
	}
	entry, err := register()
	if err != nil {
		return bootEntry{}, err
	}
	return entry, nil
}
