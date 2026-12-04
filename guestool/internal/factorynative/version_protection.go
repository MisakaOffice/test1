package factorynative

import "regexp"

var generatedImmutableFile = regexp.MustCompile(`^(version|blank)-[1-9][0-9]{0,8}\.vhdx$`)
var generatedWorkingFile = regexp.MustCompile(`^(draft|stage|retired)-[0-9a-f]{32}\.vhdx$`)

func mutableProtectionTarget(name string) bool { return generatedImmutableFile.MatchString(name) }

type versionProof struct {
	File sealedFile
	Full [32]byte
}
