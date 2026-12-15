import { createContext, useContext, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useOverlayKeys } from './overlayStack'

const OverlayDepth = createContext(0)

function OverlayKeys({ onClose }: { onClose: () => void }) {
  useOverlayKeys(true, onClose)
  return null
}

export function OverlayPortal({ className, onClose, children }: {
  className: string; onClose: () => void; children: ReactNode
}) {
  const depth = useContext(OverlayDepth)
  if (typeof document === 'undefined') return null
  return createPortal(
    <div className={className} style={{ zIndex: 50 + depth }}>
      {/* Register before nested dialogs even when they mount in the same commit. */}
      <OverlayKeys onClose={onClose} />
      <OverlayDepth value={depth + 1}>{children}</OverlayDepth>
    </div>,
    document.body,
  )
}
