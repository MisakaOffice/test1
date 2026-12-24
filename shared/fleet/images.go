package fleet

import (
	"encoding/hex"
	"strconv"
	"strings"
)

type ImageComparison struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	Target System `json:"target"`
	Behind uint64 `json:"behind"`
}

func ValidDigest(value string) bool {
	if len(value) != 64 || strings.Trim(value, "0") == "" {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func imageRevision(item System) (uint64, bool) {
	if item.ID == "" || item.Alias == "" || item.OS != "windows" && item.OS != "linux" || strings.TrimSpace(item.LineageID) == "" || !ValidDigest(item.V0SHA256) || !ValidDigest(item.ContentSHA256) {
		return 0, false
	}
	if item.Revision == "V0" {
		return 0, strings.EqualFold(item.ContentSHA256, item.V0SHA256)
	}
	raw, ok := strings.CutPrefix(item.Revision, "V1 r")
	revision, err := strconv.ParseUint(raw, 10, 64)
	return revision, ok && err == nil && revision > 0 && strconv.FormatUint(revision, 10) == raw
}

func CompareImage(source System, device Terminal) ImageComparison {
	result := ImageComparison{}
	describe := func(state, reason string) ImageComparison { result.State, result.Reason = state, reason; return result }
	if source.BlockedReason != "" {
		return describe("conflict", "源映像："+source.BlockedReason)
	}
	head, valid := imageRevision(source)
	if !valid {
		return describe("unknown", "源映像缺少可核验的版本或内容指纹")
	}
	if device.Systems == nil {
		return describe("unknown", "未取得目标系统清单")
	}
	found := false
	for _, item := range device.Systems {
		if !strings.EqualFold(item.Alias, source.Alias) {
			continue
		}
		if found || item.Alias != source.Alias {
			return describe("conflict", "目标别名重复或大小写不一致")
		}
		result.Target, found = item, true
	}
	if !found {
		return describe("full", "未找到对应别名，需在本机核对后全量首装")
	}
	target := result.Target
	if target.BlockedReason != "" {
		return describe("conflict", target.BlockedReason)
	}
	if target.OS != source.OS || target.LineageID != "" && target.LineageID != source.LineageID || ValidDigest(target.V0SHA256) && !strings.EqualFold(target.V0SHA256, source.V0SHA256) {
		return describe("conflict", "系统类型、映像家族或根还原点不同")
	}
	if strings.HasPrefix(target.Revision, "V0 r") {
		return describe("conflict", "目标已回滚到 V0，需核对已发布的 V1")
	}
	current, valid := imageRevision(target)
	if !valid {
		return describe("unknown", "目标版本或内容指纹不完整")
	}
	switch {
	case current > head:
		return describe("newer", "目标修订高于源，不降级")
	case current < head:
		result.Behind = head - current
		return describe("incremental", "可进行增量预检，实际传输量由同传端核算")
	case !strings.EqualFold(target.ContentSHA256, source.ContentSHA256):
		return describe("conflict", "修订号相同但内容指纹不同")
	default:
		return describe("current", "修订和内容指纹一致")
	}
}
