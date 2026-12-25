import { computed, ref } from "vue";
import { CloudDownloadOutlined, UsbOutlined } from "@ant-design/icons-vue";
import { deploymentHint } from "./desktopTypes";
import type { useDesktopState } from "./useDesktopState";
import type { useInventory } from "./useInventory";
import { requireAdminAuth } from "../auth/useAdminAuth";

type Context = Pick<ReturnType<typeof useDesktopState>,
    | "props" | "addNotice" | "systems" | "showLan" | "receiveNew" | "autoStartId" | "trigger" | "locked"
  > &
  Pick<ReturnType<typeof useInventory>, "loadImports" | "windowsBoot">;

export function useAddSystem(context: Context) {
  const {
    props, addNotice, systems, showLan, receiveNew, autoStartId, trigger, locked, loadImports
  } = context;

  const addStep = ref<"source" | "media">();
  const addSource = ref<"network" | "media" | "">("");
  const windowsFirstInstall = computed(() => !!props.capabilities?.includes("lan-windows-first-install") && !systems.value.some(system => system.osType === "windows"));
  const canReceiveNew = computed(() => props.p3Manage || windowsFirstInstall.value);
  const sourceChoices = computed(() => [
    { value: "network" as const, title: "通过网络同传接收", icon: CloudDownloadOutlined, disabled: !canReceiveNew.value,
      description: windowsFirstInstall.value ? (props.p3Manage ? "接收新 Linux 系统或首次安装 Windows" : "通过局域网首次安装 Windows") :
        props.p3Manage ? "接收新 Linux 系统；Windows 请用移动盘导入" : "本机未配置 Linux 存储池或 Windows 首装策略" },
    { value: "media" as const, title: "通过移动盘导入", icon: UsbOutlined, disabled: !props.canAdd,
      description: props.canAdd ? "从 U 盘或移动硬盘导入映像" : "本机暂不支持移动盘导入" }
  ]);
  const canContinueAdd = computed(() => !locked.value && sourceChoices.value.some(choice => choice.value === addSource.value && !choice.disabled));
  function chooseAddSource(event: MouseEvent): void {
    if (locked.value) return;
    const sourceElement = event.currentTarget as HTMLElement;
    requireAdminAuth(() => {
      autoStartId.value = "";
      trigger.value = sourceElement;
      addSource.value = "";
      addStep.value = "source";
    });
  }
  function continueAdd(): void {
    if (addStep.value !== "source" || !canContinueAdd.value) return;
    addNotice.value = "";
    if (addSource.value === "network") {
      addStep.value = undefined;
      receiveNew.value = true;
      showLan.value = true;
    } else {
      addStep.value = "media";
    }
  }
  function systemAdded(name: string, instanceId: string, storageOnly?: boolean): void {
    addStep.value = undefined;
    autoStartId.value = "";
    const deploy = storageOnly === false && props.canInspect && props.canDeploy;
    if (storageOnly || deploy) context.windowsBoot.value[`pool:${instanceId}`] = storageOnly ? "assets-missing" : "deployment-needed";
    addNotice.value = storageOnly
      ? { warning: `已导入 ${name}（仅保存映像）。未配置 Windows 引导，当前无法启动。` }
      : `已导入 ${name}。${storageOnly === false ? "已准备 Windows 引导文件，" : ""}尚未验证原生启动，不会自动启动。${deploy ? deploymentHint : ""}`;
    if (props.listImports) void loadImports();
  }

  return {
    addStep, addSource, windowsFirstInstall, canReceiveNew, sourceChoices, canContinueAdd, chooseAddSource,
    continueAdd, systemAdded
  };
}
