/**
 * Which views the log page offers, by node capability.
 *
 * Raw viewing (paged history plus live tail) is a primitive the standalone
 * agent implements, so it always works. Structured views, the traffic
 * dashboard and index management need the controller-side indexer, which an
 * agent does not have: only a node advertising `logs_index` gets them. On any
 * other agent the page must default to Raw and never ask for the index status.
 */

/** UI capability of a node whose logs the controller indexes. */
export const LOGS_INDEX_CAPABILITY = 'logs_index'

export type NginxLogView = 'raw' | 'structured' | 'dashboard'

export interface LogViewGateContext {
  /** The selected node advertises `logs_index`. */
  supportsIndexedViews: boolean
  isErrorLog: boolean
  /** Result of the index status request, `null` while unknown. */
  indexingEnabled: boolean | null
  /** A plugin registered a view for the current log. */
  hasPluginViews: boolean
}

/** View opened when the URL does not pick one. */
export function defaultLogView(supportsIndexedViews: boolean, isErrorLog: boolean): 'raw' | 'structured' {
  return isErrorLog || !supportsIndexedViews
    ? 'raw'
    : 'structured'
}

/** The index status request only makes sense where the index can exist. */
export function shouldLoadLogIndexingStatus(supportsIndexedViews: boolean): boolean {
  return supportsIndexedViews
}

/**
 * Resolve the requested view to one the node can actually render. Error logs
 * have no traffic dashboard, and a node without the index has no structured
 * views at all.
 */
export function resolveLogView(requested: string, context: Pick<LogViewGateContext, 'supportsIndexedViews' | 'isErrorLog'>): string {
  if (requested === 'dashboard' && context.isErrorLog)
    return 'raw'

  if ((requested === 'structured' || requested === 'dashboard') && !context.supportsIndexedViews)
    return 'raw'

  return requested
}

/**
 * Whether the view switch is worth showing. It is hidden while Raw is the only
 * built-in view: on an agent without the index, and on an error log whose
 * index is off. A plugin view always keeps the switch.
 */
export function showsLogViewToggle(context: LogViewGateContext): boolean {
  if (context.hasPluginViews)
    return true

  if (!context.supportsIndexedViews)
    return false

  return !context.isErrorLog || context.indexingEnabled === true
}

/** Built-in views the segmented control may offer. */
export function indexedLogViews(supportsIndexedViews: boolean, isErrorLog: boolean): NginxLogView[] {
  if (!supportsIndexedViews)
    return []

  return isErrorLog
    ? ['structured']
    : ['structured', 'dashboard']
}

/** Whether the Log List card of the log home page applies. */
export function showsLogListEntry(supportsIndexedViews: boolean): boolean {
  return supportsIndexedViews
}
