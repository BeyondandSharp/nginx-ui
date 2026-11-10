/** Plain object guard used by parsers and API normalizers. */
export type PlainObject = Record<string, unknown>

/** Reports whether value is a non-null object of any shape. */
export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}

/** Returns value as a plain object, or undefined for arrays and non-objects. */
export function asRecord(value: unknown): Record<string, unknown> | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : undefined
}

/** Reports whether value is a plain (non-array) object. */
export function isPlainObject(value: unknown): value is PlainObject {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}
