package agent

import (
	"testing"

	"golang.org/x/sys/windows"
)

func protectFixture(test *testing.T, path string, weak bool) {
	test.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		test.Skip("private directory ACL fixture requires an elevated test process")
	}
	rules := "O:BAD:P(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)"
	if weak {
		rules += "(A;;FR;;;WD)"
	}
	descriptor, err := windows.SecurityDescriptorFromString(rules)
	if err != nil {
		test.Fatal(err)
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		test.Fatal(err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		test.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, acl, nil); err != nil {
		test.Fatal(err)
	}
}
