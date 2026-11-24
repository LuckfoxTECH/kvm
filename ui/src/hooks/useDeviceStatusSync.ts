import { useEffect } from "react";

import { useHidStore, useRTCStore, useSettingsStore, useVideoStore, useVpnStore } from "@/hooks/stores";
import type { HidState } from "@/hooks/stores";
import type { JsonRpcRequest, useJsonRpc } from "@/hooks/useJsonRpc";
import { bumpUsbEmulationEpoch, currentUsbEmulationEpoch } from "@/hooks/usbStateEpoch";
import {
  applyVideoInputState, getVideoInputStateRevision, invalidateVideoInputState,
  type VideoInputStatePayload,
} from "@/hooks/videoInputState";

let usbRevision = 0;
let connectionGeneration = 0;
// Developer mode decides whether the KVM terminal and the raw config editors are
// reachable, so every screen needs it, not just the settings page that can flip
// it. The revision lets a manual toggle win over a poll that was already in
// flight when the toggle happened.
let devModeRevision = 0;
export const getDevModeRevision = () => devModeRevision;
export const bumpDevModeRevision = () => {
  devModeRevision++;
};
export const getDeviceStatusGeneration = () => connectionGeneration;

function applyDevMode(value: unknown) {
  const enabled = Boolean((value as { enabled?: boolean } | null)?.enabled);
  useSettingsStore.getState().setDeveloperMode(enabled);
}

function applyUsbState(value: unknown) {
  usbRevision++;
  useHidStore.getState().setUsbState(
    (typeof value === "string" ? value : "unknown") as HidState["usbState"],
  );
}

function applyVideoState(value: unknown) {
  const payload = value as VideoInputStatePayload | null;
  if (!payload || typeof payload.ready !== "boolean") {
    invalidateVideoInputState();
    return;
  }
  const store = useVideoStore.getState();
  applyVideoInputState(payload, store.setHdmiState, store.setVideoInput);
}

export function handleDeviceStatusEvent(event: JsonRpcRequest) {
  switch (event.method) {
    case "usbState":
      applyUsbState(event.params);
      return true;
    case "videoInputState":
      applyVideoState(event.params);
      return true;
    case "usbEmulationState":
      if (typeof event.params === "boolean") {
        bumpUsbEmulationEpoch();
        useHidStore.getState().setUsbEmulationEnabled(event.params);
      }
      return true;
    default:
      return false;
  }
}

function invalidateDeviceStatus() {
  connectionGeneration++;
  applyUsbState("unknown");
  invalidateVideoInputState();
  useVpnStore.setState(state => ({
    tailScaleConnectionState: "disconnected",
    zeroTierConnectionState: "disconnected",
    tunnelEntries: Object.fromEntries(Object.entries(state.tunnelEntries).map(([key, entry]) => [
      key, { ...entry, up: false, state: "unknown", detail: undefined },
    ])),
  }));
}

// Pushes give immediate updates; snapshots repair missed events and HTTP sessions.
export function useDeviceStatusSync(
  send: ReturnType<typeof useJsonRpc>[0],
  enabled = true,
) {
  const forceHttp = useSettingsStore(state => state.forceHttp);
  const channel = useRTCStore(state => state.rpcDataChannel);

  useEffect(() => {
    let disposed = false;
    const pending = new Map<string, { id: number; timer: ReturnType<typeof setTimeout> }>();
    let sequence = 0;
    const usable = () => enabled && (forceHttp || channel?.readyState === "open");

    const query = (
      method: string,
      getRevision: () => number,
      apply: (value: unknown) => void,
      fail: () => void,
    ) => {
      if (!usable() || pending.has(method)) return;
      const revision = getRevision();
      const id = ++sequence;
      const timer = setTimeout(() => {
        pending.delete(method);
        if (!disposed && getRevision() === revision) fail();
      }, 2000);
      pending.set(method, { id, timer });
      send(method, {}, response => {
        if (disposed || !usable() || pending.get(method)?.id !== id) return;
        clearTimeout(timer);
        pending.delete(method);
        // A newer push or manual toggle must win over an older query response.
        if (getRevision() !== revision) return;
        if ("error" in response) fail();
        else apply(response.result);
      });
    };

    const refresh = () => {
      query("getUSBState", () => usbRevision, applyUsbState, () => applyUsbState("unknown"));
      query("getDevModeState", getDevModeRevision, applyDevMode, () => applyDevMode(null));
      query("getVideoState", getVideoInputStateRevision, applyVideoState, invalidateVideoInputState);
      query("getUsbEmulationState", currentUsbEmulationEpoch, value => {
        if (typeof value === "boolean") useHidStore.getState().setUsbEmulationEnabled(value);
      }, () => {});
    };
    const clearPending = () => {
      pending.forEach(request => clearTimeout(request.timer));
      pending.clear();
    };
    const opened = () => {
      if (forceHttp) return;
      clearPending();
      invalidateDeviceStatus();
      refresh();
    };
    const closed = () => {
      clearPending();
      if (!forceHttp) invalidateDeviceStatus();
    };

    invalidateDeviceStatus();
    refresh();
    channel?.addEventListener("open", opened);
    channel?.addEventListener("close", closed);
    channel?.addEventListener("error", closed);
    const timer = window.setInterval(refresh, forceHttp ? 1000 : 3000);
    const visibilityChanged = () => {
      if (document.visibilityState === "visible") refresh();
    };
    document.addEventListener("visibilitychange", visibilityChanged);
    return () => {
      disposed = true;
      clearPending();
      window.clearInterval(timer);
      channel?.removeEventListener("open", opened);
      channel?.removeEventListener("close", closed);
      channel?.removeEventListener("error", closed);
      document.removeEventListener("visibilitychange", visibilityChanged);
    };
  }, [channel, enabled, forceHttp, send]);
}
