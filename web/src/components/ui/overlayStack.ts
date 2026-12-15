import { useEffect, useEffectEvent } from 'react'

type KeyHandler = (event: KeyboardEvent) => void
const overlayStack: KeyHandler[] = []

function dispatchKey(event: KeyboardEvent) {
  if (event.defaultPrevented || event.isComposing || event.keyCode === 229) return
  overlayStack.at(-1)?.(event)
}

export function useOverlayKeys(open: boolean, close: () => void, onKey?: KeyHandler) {
  // Changes to the callbacks must not move an existing overlay up the stack.
  const handleKey = useEffectEvent((event: KeyboardEvent) => {
    if (event.key === 'Escape') {
      event.preventDefault()
      if (!event.repeat) close()
    } else onKey?.(event)
  })
  useEffect(() => {
    if (!open) return
    const handler: KeyHandler = event => handleKey(event)
    overlayStack.push(handler)
    if (overlayStack.length === 1) window.addEventListener('keydown', dispatchKey)
    return () => {
      overlayStack.splice(overlayStack.indexOf(handler), 1)
      if (!overlayStack.length) window.removeEventListener('keydown', dispatchKey)
    }
  }, [open])
}
