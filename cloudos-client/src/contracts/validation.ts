export function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

export function hasText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

export function isByteCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

export function isUniqueList<Item>(value: unknown, isItem: (item: unknown) => item is Item, key: (item: Item) => string): value is Item[] {
  return Array.isArray(value) && value.every(isItem) && new Set(value.map(key)).size === value.length;
}
