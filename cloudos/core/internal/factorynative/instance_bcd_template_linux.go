package factorynative

func readProvisionedInstanceBCD() ([]byte, error) {
	return readLocalDistributionFile(instanceColdBCDPath, instanceBCDMax)
}
