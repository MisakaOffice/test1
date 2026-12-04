package datamount

import "testing"

func TestACLOnlyRecognizesRegisteredIdentity(t *testing.T) {
	trusted := []accessGrant{{sid: localSystemSID}, {sid: administratorsSID}}
	user := accessGrant{sid: testSID, mask: userDataAccess}
	if !restrictsAccess(administratorsSID, "", trusted) || !restrictsAccess(localSystemSID, testSID, append(trusted, user)) {
		t.Fatal("expected ACL rejected")
	}
	for _, test := range []struct {
		name   string
		owner  string
		user   string
		grants []accessGrant
	}{
		{"untrusted object owner", testSID, testSID, append(trusted, user)},
		{"other principal", localSystemSID, testSID, append(trusted, user, accessGrant{sid: "S-1-1-0"})},
		{"user on host", localSystemSID, "", append(trusted, user)},
		{"inherit only", localSystemSID, testSID, append(trusted, accessGrant{sid: testSID, mask: userDataAccess, inheritOnly: true})},
		{"missing write", localSystemSID, testSID, append(trusted, accessGrant{sid: testSID, mask: userDataAccess &^ 2})},
		{"may change ACL", localSystemSID, testSID, append(trusted, accessGrant{sid: testSID, mask: userDataAccess | 0x40000})},
		{"empty ACL", localSystemSID, "", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if restrictsAccess(test.owner, test.user, test.grants) {
				t.Fatal("unsafe ACL accepted")
			}
		})
	}
}
