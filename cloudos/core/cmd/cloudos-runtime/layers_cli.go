package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"clouddesktop/cloudos/core/internal/layerboot"
	"clouddesktop/cloudos/core/internal/layerstore"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
	"clouddesktop/cloudos/core/internal/winpackage"
)

const layerSystemsDir = "/tci/systems"
const layerFirmwareArtifact = "/usr/local/share/cloudos/firmware/CloudOSLayer.efi"
const layerDriverPackage = "/usr/local/share/cloudos/windows/layerdisk"

var errLayerArguments = errors.New("invalid layer command arguments")
var layerIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type layerPlan struct {
	Status string `json:"status"`
	Ready  bool   `json:"ready"`
	Reason string `json:"reason"`
	Image  string `json:"image,omitempty"`
}

func badLayerArguments(command, reason string) error {
	return &cloudosruntime.Error{Code: "invalid-layer-arguments", Operation: command, Err: fmt.Errorf("%w: %s", errLayerArguments, reason)}
}

func assessWindowsPackage(status, active string) layerPlan {
	plan := layerPlan{Image: active}
	switch status {
	case "missing":
		plan.Status = "windows-driver-package-missing"
		plan.Reason = "本地差分链和 EFI 已就绪；未提供 CloudOSLayerDisk 的正式签名驱动包，尚不能进入 Windows。"
	case "invalid":
		plan.Status = "windows-driver-package-invalid"
		plan.Reason = "Windows 启动驱动包结构不符合要求。未安排重启。"
	case "signature_unavailable":
		plan.Status = "windows-driver-signature-unverified"
		plan.Reason = "驱动包已找到；当前运行环境不能按 Windows 内核策略验证签名。请在受控 Windows 环境核对同一份包。"
	case "signature_rejected":
		plan.Status = "windows-driver-signature-rejected"
		plan.Reason = "Windows 内核策略未认可此驱动包或其文件签名。未安排重启。"
	case "signature_verified":
		plan.Status = "windows-handoff-unverified"
		plan.Reason = "包签名已验证，但不能据此认定选中镜像已离线安装启动驱动或 Windows 已实际接管 L2。未安排重启。"
	default:
		plan.Status = "windows-driver-inspection-failed"
		plan.Reason = "不能核验驱动包；未安排重启，也不会回退写整盘。"
	}
	return plan
}

func assessLayerFirmware(ctx context.Context, loader, active string) layerPlan {
	if err := layerboot.ValidateLoader(loader); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return layerPlan{Status: "firmware-not-installed", Image: active, Reason: "已验证本地差分链；当前 CloudOS 未安装分层 EFI 组件，未安排重启。"}
		}
		return layerPlan{Status: "firmware-invalid", Image: active, Reason: "差分链已验证，但不能读取有效的 x64 EFI 应用；请检查 CloudOS 介质。未安排重启。"}
	}
	report, err := winpackage.Inspect(ctx, layerDriverPackage)
	if err != nil {
		return assessWindowsPackage("inspection_error", active)
	}
	return assessWindowsPackage(string(report.Status), active)
}

func handleLayers(ctx context.Context, command string, args []string) (any, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var request layerstore.Request
	flags.StringVar(&request.SystemsDir, "systems-dir", layerSystemsDir, "managed image repository")
	flags.StringVar(&request.SystemID, "system-id", "", "registered system id")
	flags.StringVar(&request.Version, "version", "", "published version (empty selects current)")
	flags.StringVar(&request.Role, "role", "guest", "guest, user, or admin")
	var bundle layerboot.BundleRequest
	if command == "layer-publish" {
		flags.StringVar(&request.NewVersion, "new-version", "", "unique new release id")
	}
	if command == "layer-stage" {
		flags.StringVar(&bundle.Output, "output-dir", "", "new directory for an offline handoff bundle")
		flags.StringVar(&bundle.Loader, "loader", layerFirmwareArtifact, "CloudOS x64 EFI application")
		flags.StringVar(&bundle.Volume, "volume", "", "GPT partition GUID of image filesystem")
		flags.StringVar(&bundle.TrialESP, "dedicated-trial-esp", "", "optional dedicated test ESP GUID: also export its removable-media fallback to the new bundle only")
		flags.StringVar(&bundle.Directory, "volume-dir", "", "EFI path of system directory relative to the image volume")
	}
	if err := flags.Parse(args); err != nil {
		return nil, badLayerArguments(command, err.Error())
	}
	validID := func(value string) bool { return layerIdentifier.MatchString(value) && !strings.HasSuffix(value, ".") }
	if flags.NArg() != 0 || !filepath.IsAbs(request.SystemsDir) || !validID(request.SystemID) || (request.Version != "" && !validID(request.Version)) {
		return nil, badLayerArguments(command, "expected an absolute repository and valid system/version identifiers")
	}
	if request.Role != "guest" && request.Role != "user" && request.Role != "admin" {
		return nil, badLayerArguments(command, "unknown role")
	}
	if command == "layer-publish" && (request.Role != "admin" || !validID(request.NewVersion)) {
		return nil, badLayerArguments(command, "publish needs an administrator layer and a new version id")
	}
	if command == "layer-stage" {
		if !filepath.IsAbs(bundle.Output) || !filepath.IsAbs(bundle.Loader) {
			return nil, badLayerArguments(command, "offline export needs absolute output and loader paths")
		}
		if _, err := layerboot.Config(bundle.Volume, bundle.Directory, "selection.qcow2"); err != nil {
			return nil, badLayerArguments(command, err.Error())
		}
	}
	if command == "layer-boot-plan" || command == "layer-stage" {
		state, err := layerstore.Run(ctx, "inspect", request)
		if err != nil {
			return nil, &cloudosruntime.Error{Code: "layer-inspection-failed", Operation: command, Err: err}
		}
		if state.Image == "" {
			if command == "layer-boot-plan" {
				return layerPlan{Status: "layer-not-prepared", Reason: "请先准备所选版本和角色的活动差分盘。"}, nil
			}
			return nil, &cloudosruntime.Error{Code: "layer-not-prepared", Operation: command, Err: errors.New("prepare the selected role and version first")}
		}
		if command == "layer-boot-plan" {
			return assessLayerFirmware(ctx, layerFirmwareArtifact, state.Image), nil
		}
		bundle.Image = state.Image
		result, err := layerboot.Stage(bundle)
		if err != nil {
			return nil, &cloudosruntime.Error{Code: "layer-stage-failed", Operation: command, Err: err}
		}
		return result, nil
	}
	state, err := layerstore.Run(ctx, strings.TrimPrefix(command, "layer-"), request)
	if err != nil {
		return nil, &cloudosruntime.Error{Code: "layer-operation-failed", Operation: command, Err: err}
	}
	return state, nil
}
