import { describe, expect, it } from "vitest"
import {
  ClientEnvironmentSnapshot,
  computeAdaptivePollDelay,
  getDynamicHistoryItemBudget,
} from "./env"

const baseEnv: ClientEnvironmentSnapshot = {
  deviceMemoryGB: 4,
  cpuCores: 4,
  saveData: false,
  effectiveType: "4g",
  rttMs: 40,
  downlinkMbps: 10,
  freeJSHeapBytes: null,
  heapUsageRatio: null,
}

describe("client environment dynamic adaptation", () => {
  it("scales history snapshot budget continuously with device memory and live JS heap", () => {
    const lowRam = getDynamicHistoryItemBudget({
      ...baseEnv,
      deviceMemoryGB: 0.5,
      cpuCores: 1,
    })
    const midRam = getDynamicHistoryItemBudget({
      ...baseEnv,
      deviceMemoryGB: 4,
      cpuCores: 4,
    })
    const highRam = getDynamicHistoryItemBudget({
      ...baseEnv,
      deviceMemoryGB: 16,
      cpuCores: 8,
    })
    expect(lowRam).toBeGreaterThan(0)
    expect(lowRam).toBeLessThan(midRam)
    expect(midRam).toBeLessThan(highRam)

    // Live heap pressure shrinks budget smoothly and disables retention above 85% heap usage
    const roomyHeap = getDynamicHistoryItemBudget({
      ...baseEnv,
      freeJSHeapBytes: 512 * 1024 * 1024,
      heapUsageRatio: 0.25,
    })
    const tightHeap = getDynamicHistoryItemBudget({
      ...baseEnv,
      freeJSHeapBytes: 64 * 1024 * 1024,
      heapUsageRatio: 0.75,
    })
    const criticalHeap = getDynamicHistoryItemBudget({
      ...baseEnv,
      freeJSHeapBytes: 16 * 1024 * 1024,
      heapUsageRatio: 0.9,
    })
    expect(tightHeap).toBeLessThan(roomyHeap)
    expect(criticalHeap).toBe(0)
  })

  it("adapts background poll delay to device capability, network link, latency, and idle streak", () => {
    const activeFast = computeAdaptivePollDelay(
      { lastDurationMs: 25, changed: true, idleStreak: 0 },
      baseEnv,
    )
    const activeLowEndSlowNet = computeAdaptivePollDelay(
      { lastDurationMs: 180, changed: true, idleStreak: 0 },
      {
        ...baseEnv,
        deviceMemoryGB: 1,
        cpuCores: 1,
        effectiveType: "3g",
        rttMs: 220,
        saveData: true,
      },
    )
    expect(activeLowEndSlowNet).toBeGreaterThan(activeFast)

    const idle1 = computeAdaptivePollDelay(
      { lastDurationMs: 25, changed: false, idleStreak: 1 },
      baseEnv,
    )
    const idle8 = computeAdaptivePollDelay(
      { lastDurationMs: 25, changed: false, idleStreak: 8 },
      baseEnv,
    )
    expect(idle1).toBeGreaterThan(activeFast)
    expect(idle8).toBeGreaterThan(idle1)
  })
})
