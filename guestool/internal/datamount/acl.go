package datamount

const (
	localSystemSID    = "S-1-5-18"
	administratorsSID = "S-1-5-32-544"
	userDataAccess    = 0x001201bf
)

type accessGrant struct {
	sid         string
	mask        uint32
	inheritOnly bool
}

func restrictsAccess(ownerSID, allowedUser string, grants []accessGrant) bool {
	const forbidden = 0x10000000 | 0x00040000 | 0x00080000
	if (ownerSID != localSystemSID && ownerSID != administratorsSID) || len(grants) == 0 {
		return false
	}
	var actual uint32
	for _, grant := range grants {
		if grant.sid == localSystemSID || grant.sid == administratorsSID {
			continue
		}
		if allowedUser == "" || grant.sid != allowedUser || grant.mask&forbidden != 0 {
			return false
		}
		if !grant.inheritOnly {
			actual |= grant.mask
		}
	}
	return allowedUser == "" || actual&userDataAccess == userDataAccess
}
