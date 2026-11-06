/**
 * Controller pages that a runtime node cannot serve. The controller renders the
 * supported pages itself; anything that assumes a full Nginx UI peer is hidden.
 */
const unsupportedPrefixes = [
  'preference',
  'backup',
  'notifications',
  'users',
  'ingresses',
  'nodes',
  'profile',
]

/** Accepts both route-module paths ("sites") and URL paths ("/sites"). */
export function isRuntimeRouteSupported(path: string): boolean {
  const first = path.replace(/^\//, '').split('/')[0]
  return !unsupportedPrefixes.includes(first)
}
