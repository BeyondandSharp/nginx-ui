/** Formats a host and port as host:port, bracketing IPv6 literals. */
export function formatSocketAddress(host: string, port: string): string {
  if (host.includes(':') && !host.startsWith('['))
    return `[${host}]:${port}`
  return `${host}:${port}`
}
