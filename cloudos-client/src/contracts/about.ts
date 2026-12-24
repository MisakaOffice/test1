export const OPEN_DEVELOPER_CHANNEL = "cloudos:open-developer";

export const DEVELOPER_LINKS = [
  { name: "JiuXIa2025", url: "https://github.com/JiuXIa2025" },
  { name: "MatrixClassTeam", url: "https://github.com/MatrixClass" }
] as const;

export function isDeveloperURL(value: unknown): value is string {
  return typeof value === "string" && DEVELOPER_LINKS.some((link) => link.url === value);
}
