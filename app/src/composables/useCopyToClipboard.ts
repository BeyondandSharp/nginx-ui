import { copyText } from '@/lib/helper'
import { useGlobalApp } from './useGlobalApp'

/** Clipboard write with the shared empty, success and error feedback. */
export function useCopyToClipboard() {
  const { message } = useGlobalApp()

  return async (text: string, label: string) => {
    if (!text) {
      message.warning($gettext('Nothing to copy'))
      return
    }
    try {
      await copyText(text)
      message.success($gettext('{label} copied to clipboard').replace('{label}', label))
    }
    catch (error) {
      console.error(error)
      message.error($gettext('Failed to copy to clipboard'))
    }
  }
}
