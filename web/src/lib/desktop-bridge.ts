type TauriInvoke = <T>(command: string, args?: Record<string, unknown>) => Promise<T>

interface TauriGlobal {
  core?: {
    invoke?: TauriInvoke
  }
}

declare global {
  interface Window {
    __TAURI__?: TauriGlobal
  }
}

export interface DesktopServiceState {
  url: string
  port: number
  pid?: number
  external: boolean
  data_dir: string
  log_dir: string
  sidecar: string
}

export interface DesktopUpdateCheck {
  current_version: string
  latest_version: string
  has_update: boolean
  download_url?: string
  notes?: string
}

function invoke<T>(command: string, args?: Record<string, unknown>) {
  const fn = window.__TAURI__?.core?.invoke
  if (!fn) {
    return Promise.reject(new Error("cc-stand Desktop bridge is unavailable"))
  }
  return fn<T>(command, args)
}

export const desktopBridge = {
  isAvailable() {
    return typeof window !== "undefined" && !!window.__TAURI__?.core?.invoke
  },
  serviceStatus() {
    return invoke<DesktopServiceState>("service_status")
  },
  restartService() {
    return invoke<DesktopServiceState>("restart_service")
  },
  openLogDir() {
    return invoke<void>("open_log_dir")
  },
  openDataDir() {
    return invoke<void>("open_data_dir")
  },
  diagnosticSummary() {
    return invoke<string>("diagnostic_summary")
  },
  checkUpdate(manifestUrl: string, currentVersion: string) {
    return invoke<DesktopUpdateCheck>("check_update", {
      manifestUrl,
      currentVersion,
    })
  },
}
