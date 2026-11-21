import { useEffect } from "react";

import { useRTCStore, useSettingsStore, useVpnStore, type TunnelKey } from "@/hooks/stores";
import { useJsonRpc } from "@/hooks/useJsonRpc";

// The bottom bar is always visible, so status must refresh even with closed drawers.
const POLL_MS = 5000;

// The device answers getTunnelStates from a single /proc scan, so one round trip
// covers every flag tunnel. The netbird detail comes from a separate external CLI
// on the device (the expensive part), so its connection state and address are
// refreshed less often, except when the page becomes visible again.
const NETBIRD_DETAIL_EVERY = 4;

// Tunnels whose whole status is `{ running: bool }`, keyed by the field the
// getTunnelStates response carries for them.
const FLAG_TUNNELS: TunnelKey[] = [
  "wireguard",
  "easytier",
  "vnt",
  "vnt2",
  "frpc",
  "npc",
  "cloudflared",
];

type TunnelStates = Partial<Record<TunnelKey, boolean>>;

export function useRemoteTunnels(enabled = true) {
  const [send] = useJsonRpc();
  const setTunnelEntry = useVpnStore(state => state.setTunnelEntry);
  const channel = useRTCStore(state => state.rpcDataChannel);
  const forceHttp = useSettingsStore(state => state.forceHttp);

  useEffect(() => {
    if (!enabled) return;
    let disposed = false;
    let round = 0;
    let flagTimer: ReturnType<typeof setTimeout> | undefined;
    let netbirdTimer: ReturnType<typeof setTimeout> | undefined;
    const usable = () => !disposed && (forceHttp || channel?.readyState === "open");

    const queryFlagTunnels = () => {
      if (!usable() || flagTimer !== undefined) return;
      // One shared timeout for the whole round instead of one timer per tunnel.
      const timer = setTimeout(() => {
        if (flagTimer !== timer) return;
        flagTimer = undefined;
        if (usable()) {
          FLAG_TUNNELS.forEach(key => setTunnelEntry(key, { up: false, state: "unknown" }));
        }
      }, 2000);
      flagTimer = timer;
      send("getTunnelStates", {}, resp => {
        if (!usable() || flagTimer !== timer) return;
        clearTimeout(timer);
        flagTimer = undefined;
        if ("error" in resp) {
          FLAG_TUNNELS.forEach(key => setTunnelEntry(key, { up: false, state: "unknown" }));
          return;
        }
        const states = (resp.result || {}) as TunnelStates;
        FLAG_TUNNELS.forEach(key => {
          const running = Boolean(states[key]);
          setTunnelEntry(key, { up: running, state: running ? "connected" : "closed" });
        });
      });
    };

    const queryNetbirdDetail = () => {
      if (!usable() || netbirdTimer !== undefined) return;
      const timer = setTimeout(() => {
        if (netbirdTimer !== timer) return;
        netbirdTimer = undefined;
        if (usable()) setTunnelEntry("netbird", { up: false, state: "unknown" });
      }, 2000);
      netbirdTimer = timer;
      send("getNetbirdStatus", {}, resp => {
        if (!usable() || netbirdTimer !== timer) return;
        clearTimeout(timer);
        netbirdTimer = undefined;
        if ("error" in resp) {
          setTunnelEntry("netbird", { up: false, state: "unknown" });
          return;
        }
        const status = resp.result as
          | { running?: boolean; connected?: boolean; state?: string; ip?: string }
          | null;
        setTunnelEntry("netbird", {
          up: Boolean(status?.connected),
          state: status?.state || (status?.running ? "connecting" : "closed"),
          detail: status?.ip || undefined,
        });
      });
    };

    const poll = (refreshNetbird = false) => {
      if (document.visibilityState !== "visible" || !usable()) return;
      queryFlagTunnels();
      if (refreshNetbird || round % NETBIRD_DETAIL_EVERY === 0) queryNetbirdDetail();
      round += 1;
    };
    const clearPending = () => {
      clearTimeout(flagTimer);
      clearTimeout(netbirdTimer);
      flagTimer = undefined;
      netbirdTimer = undefined;
    };
    const visibilityChanged = () => {
      if (document.visibilityState === "visible") poll(true);
    };
    const channelOpened = () => poll(true);
    poll(true);
    channel?.addEventListener("open", channelOpened);
    channel?.addEventListener("close", clearPending);
    document.addEventListener("visibilitychange", visibilityChanged);
    const timer = window.setInterval(poll, POLL_MS);
    return () => {
      disposed = true;
      clearPending();
      window.clearInterval(timer);
      channel?.removeEventListener("open", channelOpened);
      channel?.removeEventListener("close", clearPending);
      document.removeEventListener("visibilitychange", visibilityChanged);
    };
  }, [channel, enabled, forceHttp, send, setTunnelEntry]);
}
