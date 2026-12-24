export type SystemCardModel = {
  value: string;
  name: string;
  osType: string;
  version?: string;
  imported: boolean;
  source?: "linux-p3";
};

export type SystemAction = "info" | "boot" | "snapshots" | "datadisk" | "images" | "export" | "import" |
  "incremental" | "deploy" | "storage" | "rename" | "delete" | "merge" | "update-mode";

export const actionLabels: Record<SystemAction, string> = {
  info: "查看信息",
  boot: "切换还原",
  snapshots: "还原点",
  datadisk: "个人数据盘",
  images: "网络同传",
  export: "导出系统映像",
  import: "导入系统映像",
  incremental: "从移动盘增量更新",
  deploy: "部署独立引导",
  storage: "存储管理",
  rename: "重命名",
  delete: "删除系统",
  merge: "合并映像",
  "update-mode": "进入映像更新模式"
};

type MenuItem = { key: SystemAction; label: string; disabled: boolean; reason?: string; divider: boolean };

const groups: SystemAction[][] = [
  ["info", "boot", "snapshots", "datadisk"],
  ["images", "export", "import", "incremental", "deploy"],
  ["storage", "rename", "delete"],
  ["merge", "update-mode"]
];

export function systemMenu(available: Partial<Record<SystemAction, boolean | string>>, labels?: Partial<Record<SystemAction, string>>): MenuItem[] {
  const items: MenuItem[] = [];
  for (const group of groups) {
    let divider = items.length > 0;
    for (const key of group) {
      const capability = available[key];
      if (capability !== true && typeof capability !== "string") continue;
      items.push({
        key, label: labels?.[key] ?? actionLabels[key], divider,
        disabled: capability !== true, reason: capability === true ? undefined : capability
      });
      divider = false;
    }
  }
  return items;
}
