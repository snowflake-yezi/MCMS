const channelName = 'mcms-session'

// The active tab sends and listens on the same channel so it won't receive its own hint.
let channel: BroadcastChannel | undefined
export function broadcastSession(key: string) {
  if (channel) channel.postMessage(key)
  else {
    try { window.localStorage.setItem(channelName, key) } catch { /* Focus also revalidates. */ }
  }
}

export function listenForSessionChange(notify: (key: string) => void) {
  try { channel = window.BroadcastChannel && new window.BroadcastChannel(channelName) }
  catch { channel = undefined }
  if (channel) channel.onmessage = event => notify(event.data)
  function storage(event: StorageEvent) {
    if (event.key === channelName && event.newValue) notify(event.newValue)
  }
  window.addEventListener('storage', storage)
  return () => {
    channel?.close()
    channel = undefined
    window.removeEventListener('storage', storage)
  }
}
