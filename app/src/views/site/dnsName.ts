/** Removes the wildcard prefix and returns the first server name. */
function firstServerName(serverName: string): string {
  return serverName.replace(/^\*\./, '').trim().split(/\s+/)[0]
}

/** Extracts the base domain (last two labels) from a server_name value. */
export function extractDomain(serverName: string): string | null {
  const firstDomain = firstServerName(serverName)
  const parts = firstDomain.split('.')
  if (parts.length >= 2)
    return parts.slice(-2).join('.')
  return firstDomain
}

/** Extracts the subdomain of a server_name relative to a base domain. */
export function extractSubdomain(serverName: string, baseDomain: string): string {
  const firstDomain = firstServerName(serverName)
  if (firstDomain === baseDomain)
    return '@'
  return firstDomain.replace(`.${baseDomain}`, '') || '@'
}
