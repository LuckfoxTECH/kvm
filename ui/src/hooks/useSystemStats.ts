import { useEffect } from "react";
import { create } from "zustand";

import { useJsonRpc } from "@/hooks/useJsonRpc";

/** One monitor sample reported by the device (getSystemStats). */
export interface SystemStatsSample {
  /** Busy CPU percentage across all cores, 0-100. */
  cpu_usage: number;
  /** Used memory percentage, 0-100. */
  mem_usage: number;
  /** SoC junction temperature in Celsius. */
  cpu_temp: number;
  /** Downstream rate on the device uplink interface, Mbit/s. */
  down_mbps: number;
  /** Upstream rate on the device uplink interface, Mbit/s. */
  up_mbps: number;
}

// Bound both sample age and count to the two-minute chart history window.
const MAX_SAMPLES = 120;

interface SystemStatsState {
  /** Samples keyed by unix second, as the stat charts expect. */
  samples: Map<number, SystemStatsSample>;
  append: (sample: SystemStatsSample) => void;
  reset: () => void;
}

export const useSystemStatsStore = create<SystemStatsState>(set => ({
  samples: new Map(),
  append: sample =>
    set(state => {
      const next = new Map(state.samples);
      const now = Math.floor(Date.now() / 1000);
      next.set(now, sample);
      for (const timestamp of next.keys()) {
        if (timestamp <= now - MAX_SAMPLES || timestamp > now) {
          next.delete(timestamp);
        }
      }
      return { samples: next };
    }),
  reset: () => set({ samples: new Map() }),
}));

/**
 * Polls the device monitor once per second while enabled.
 *
 * The device keeps the previous /proc snapshot in memory, so each call returns
 * the same one-second window the on-device screen displays.
 */
export function useSystemStatsSampler(enabled: boolean) {
  const [send] = useJsonRpc();
  const append = useSystemStatsStore(state => state.append);

  useEffect(() => {
    if (!enabled) return;
    let disposed = false;

    const tick = () => {
      if (disposed) return;
      send("getSystemStats", {}, resp => {
        if (disposed || "error" in resp) return;
        const sample = resp.result as SystemStatsSample | null;
        if (sample) append(sample);
      });
    };

    tick();
    const timer = window.setInterval(tick, 1000);
    return () => {
      disposed = true;
      window.clearInterval(timer);
    };
  }, [append, enabled, send]);
}
