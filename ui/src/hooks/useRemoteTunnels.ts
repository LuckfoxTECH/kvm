import { useEffect } from "react";

import { useRTCStore, useSettingsStore, useVpnStore, type TunnelKey } from "@/hooks/stores";
import { useJsonRpc } from "@/hooks/useJsonRpc";

// The bottom bar is always visible, so status must refresh even with closed drawers.
const POLL_MS = 5000;

// Tunnels whose whole status is `{ running: bool }`.
const FLAG_TUNNELS: Array<{ key: TunnelKey; method: string }> = [
  { key: "wireguard", method: "getWireguardStatus" },
  { key: "easytier", method: "getEasyTierStatus" },
  { key: "vnt", method: "getVntStatus" },
  { key: "vnt2", method: "getVnt2Status" },
  { key: "frpc", method: "getFrpcStatus" },
  { key: "npc", method: "getNpcStatus" },
  { key: "cloudflared", method: "getCloudflaredStatus" },
];

export function useRemoteTunnels(enabled = true) {
  const [send] = useJsonRpc();
  const setTunnelEntry = useVpnStore(state => state.setTunnelEntry);
  const channel = useRTCStore(state => state.rpcDataChannel);
  const forceHttp = useSettingsStore(state => state.forceHttp);

  useEffect(() => {
    if (!enabled) return;
    let disposed = false;
    const pending = new Map<TunnelKey, ReturnType<typeof setTimeout>>();
    const usable = () => !disposed && (forceHttp || channel?.readyState === "open");

    const query = (key: TunnelKey, method: string) => {
      if (!usable() || pending.has(key)) return;
      const timer = setTimeout(() => {
        pending.delete(key);
        if (usable()) setTunnelEntry(key, { up: false, state: "unknown" });
      }, 2000);
      pending.set(key, timer);
      send(method, {}, resp => {
        if (!usable() || pending.get(key) !== timer) return;
        clearTimeout(timer);
        pending.delete(key);
        if ("error" in resp) {
          setTunnelEntry(key, { up: false, state: "unknown" });
          return;
        }
        if (key === "netbird") {
          const status = resp.result as
            | { running?: boolean; connected?: boolean; state?: string; ip?: string }
            | null;
          setTunnelEntry(key, {
            up: Boolean(status?.connected),
            state: status?.state || (status?.running ? "connecting" : "closed"),
            detail: status?.ip || undefined,
          });
          return;
        }
        const running = Boolean((resp.result as { running?: boolean } | null)?.running);
        setTunnelEntry(key, { up: running, state: running ? "connected" : "closed" });
      });
    };
    const poll = () => {
      FLAG_TUNNELS.forEach(({ key, method }) => query(key, method));
      query("netbird", "getNetbirdStatus");
    };
    const clearPending = () => {
      pending.forEach(timer => clearTimeout(timer));
      pending.clear();
    };
    const visibilityChanged = () => {
      if (document.visibilityState === "visible") poll();
    };
    poll();
    channel?.addEventListener("open", poll);
    channel?.addEventListener("close", clearPending);
    document.addEventListener("visibilitychange", visibilityChanged);
    const timer = window.setInterval(poll, POLL_MS);
    return () => {
      disposed = true;
      clearPending();
      window.clearInterval(timer);
      channel?.removeEventListener("open", poll);
      channel?.removeEventListener("close", clearPending);
      document.removeEventListener("visibilitychange", visibilityChanged);
    };
  }, [channel, enabled, forceHttp, send, setTunnelEntry]);
}
