package factorynative

func applyWindowsInstanceChange(clearDefaultBoot bool, clear, change func() error) error {
	if clearDefaultBoot {
		if err := clear(); err != nil {
			return err
		}
	}
	return change()
}
