package factorynative

// deleteP3InstanceGuarded runs under the caller's native and P3 locks so the
// default-boot reference cannot be recreated between clearing it and removing
// the instance.
func deleteP3InstanceGuarded(verify, clearDefaultBoot, remove func() error) error {
	if err := verify(); err != nil {
		return err
	}
	if err := clearDefaultBoot(); err != nil {
		return err
	}
	return remove()
}
