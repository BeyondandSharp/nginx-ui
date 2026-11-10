import { nextTick } from 'vue'

/** Progress bar colors shared by the long-running task dialogs. */
export const progressStrokeColor = {
  from: '#108ee9',
  to: '#87d068',
}

interface AppendLogOptions {
  scrollTop?: number
  scrollToEnd?: boolean
  translate?: (text: string) => string
}

/** Appends one log line to a scrollable progress log container. */
export function appendLogLine(
  container: HTMLElement | null | undefined,
  text: string,
  options: AppendLogOptions = {},
) {
  if (!container)
    return

  const paragraph = document.createElement('p')
  paragraph.appendChild(document.createTextNode((options.translate ?? $gettext)(text)))
  container.appendChild(paragraph)

  const scroll = () => {
    container.scroll({
      top: options.scrollToEnd
        ? container.scrollHeight
        : (options.scrollTop ?? 320),
      left: 0,
      behavior: 'smooth',
    })
  }

  if (options.scrollToEnd)
    void nextTick(scroll)
  else
    scroll()
}
