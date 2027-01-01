export interface ClientEnvironmentSnapshot {
  deviceMemoryGB: number
  cpuCores: number
  saveData: boolean
  effectiveType: string
  rttMs: number
  downlinkMbps: number
  freeJSHeapBytes: number | null
  heapUsageRatio: number | null
}

export interface AdaptivePollInput {
  lastDurationMs: number
  changed: boolean
  idleStreak: number
}

interface NetworkInformationLike {
  effectiveType?: string
  rtt?: number
  downlink?: number
  saveData?: boolean
  addEventListener?: (type: string, listener: () => void) => void
  removeEventListener?: (type: string, listener: () => void) => void
}

interface PerformanceMemoryLike {
  usedJSHeapSize: number
  totalJSHeapSize: number
  jsHeapSizeLimit: number
}

const getNetworkConnection = (): NetworkInformationLike | undefined => {
  if (typeof navigator === "undefined") return undefined
  const nav = navigator as Navigator & {
    connection?: NetworkInformationLike
    mozConnection?: NetworkInformationLike
    webkitConnection?: NetworkInformationLike
  }
  return nav.connection ?? nav.mozConnection ?? nav.webkitConnection
}

export const readClientEnvironment = (): ClientEnvironmentSnapshot => {
  const nav =
    typeof navigator !== "undefined"
      ? (navigator as Navigator & { deviceMemory?: number })
      : undefined
  const perf =
    typeof performance !== "undefined"
      ? (performance as Performance & { memory?: PerformanceMemoryLike })
      : undefined

  const cpuCores = Math.max(
    1,
    Number(nav?.hardwareConcurrency) > 0 ? Number(nav?.hardwareConcurrency) : 2,
  )
  const reportedMem = Number(nav?.deviceMemory)
  const deviceMemoryGB =
    Number.isFinite(reportedMem) && reportedMem > 0
      ? reportedMem
      : Math.max(0.5, cpuCores * 0.5)

  const conn = getNetworkConnection()
  const rttMs = typeof conn?.rtt === "number" && conn.rtt > 0 ? conn.rtt : 0
  const downlinkMbps =
    typeof conn?.downlink === "number" && conn.downlink > 0 ? conn.downlink : 0

  let freeJSHeapBytes: number | null = null
  let heapUsageRatio: number | null = null
  const mem = perf?.memory
  if (
    mem &&
    typeof mem.jsHeapSizeLimit === "number" &&
    mem.jsHeapSizeLimit > 0 &&
    typeof mem.usedJSHeapSize === "number" &&
    mem.usedJSHeapSize >= 0
  ) {
    freeJSHeapBytes = Math.max(0, mem.jsHeapSizeLimit - mem.usedJSHeapSize)
    heapUsageRatio = Math.min(1, mem.usedJSHeapSize / mem.jsHeapSizeLimit)
  }

  return {
    deviceMemoryGB,
    cpuCores,
    saveData: Boolean(conn?.saveData),
    effectiveType: conn?.effectiveType ?? "",
    rttMs,
    downlinkMbps,
    freeJSHeapBytes,
    heapUsageRatio,
  }
}

/**
 * Computes how many cloned file/folder objects may be retained in navigation
 * history snapshots based on live JS heap headroom or reported device RAM/CPU,
 * shrinking automatically under heap pressure or Data Saver mode.
 */
export const getDynamicHistoryItemBudget = (
  env: ClientEnvironmentSnapshot = readClientEnvironment(),
): number => {
  const estBytesPerCachedObj = 512
  let budget: number

  if (env.freeJSHeapBytes !== null && env.heapUsageRatio !== null) {
    if (env.heapUsageRatio >= 0.85) {
      return 0
    }
    const pressureFactor = Math.max(0.1, 1 - env.heapUsageRatio)
    const usableBytes = env.freeJSHeapBytes * 0.04 * pressureFactor
    budget = Math.floor(usableBytes / estBytesPerCachedObj)
  } else {
    const approxBytes =
      env.deviceMemoryGB * 1024 * 1024 * 2 * Math.sqrt(env.cpuCores)
    budget = Math.floor(approxBytes / estBytesPerCachedObj)
  }

  if (env.saveData) {
    budget = Math.floor(budget * 0.5)
  }
  return Math.max(0, budget)
}

/**
 * Computes the next background poll delay dynamically from measured request
 * latency, network RTT / effective link class / Data Saver state, device CPU &
 * RAM capability, and consecutive idle responses.
 */
export const computeAdaptivePollDelay = (
  input: AdaptivePollInput,
  env: ClientEnvironmentSnapshot = readClientEnvironment(),
): number => {
  const measuredMs = Math.max(1, input.lastDurationMs)
  const linkRtt = env.rttMs > 0 ? env.rttMs : measuredMs

  // Scale base cadence smoothly from network RTT + request duration and
  // inverse device parallelism/memory so weaker devices and slower links
  // naturally poll less aggressively without fixed interval constants.
  const deviceLoadFactor =
    1 + 2 / Math.max(1, Math.sqrt(env.cpuCores * env.deviceMemoryGB))
  let networkFactor = 1
  if (env.effectiveType === "slow-2g") {
    networkFactor = 3.5
  } else if (env.effectiveType === "2g") {
    networkFactor = 2.5
  } else if (env.effectiveType === "3g") {
    networkFactor = 1.6
  } else if (env.downlinkMbps > 0 && env.downlinkMbps < 1.5) {
    networkFactor = 1.5
  }
  if (env.saveData) {
    networkFactor *= 2
  }

  const baseDelay =
    Math.max(measuredMs * 4, linkRtt * 3, 250 / Math.sqrt(env.cpuCores)) *
    deviceLoadFactor *
    networkFactor

  const streak = input.changed ? 0 : Math.max(0, input.idleStreak)
  const idleBackoff = 1 + Math.log2(1 + streak) * 0.85

  const maxDelay = Math.max(baseDelay * 6, linkRtt * 40)
  return Math.round(Math.min(maxDelay, baseDelay * idleBackoff))
}

export const subscribeEnvironmentChange = (
  listener: () => void,
): (() => void) => {
  const conn = getNetworkConnection()
  conn?.addEventListener?.("change", listener)
  return () => {
    conn?.removeEventListener?.("change", listener)
  }
}
