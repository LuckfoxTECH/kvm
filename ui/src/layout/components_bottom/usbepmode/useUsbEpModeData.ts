import { useCallback, useEffect, useMemo } from "react";

import {
  useAudioModeStore,
  useHidStore,
  useRTCStore,
  useSettingsStore,
  useUsbEpModeStore,
} from "@/hooks/stores";
import { useJsonRpc } from "@/hooks/useJsonRpc";
import { useUsbDeviceConfigStore } from "@/hooks/usbDeviceConfig";
import {
  bumpUsbDeviceConfigEpoch,
  currentUsbDeviceConfigEpoch,
  currentUsbEmulationEpoch,
} from "@/hooks/usbStateEpoch";
import notifications from "@/notifications";

import { UsbDeviceConfig, mouseModeForDevices } from "./usbModeOptions";

export interface UsbEpModeData {
  usbEpMode: string;
  loading: boolean;
  usbDeviceConfig: UsbDeviceConfig;
  audioMode: string;
  onUsbEpModeChange: (mode: string) => void;
  onUsbConfigChange: (devices: UsbDeviceConfig) => void;
  onAudioModeChange: (mode: string, reloadPage?: boolean) => void;
}

type UsbRpcSend = ReturnType<typeof useJsonRpc>[0];

function applyInputGates() {
  const { devices, loading } = useUsbDeviceConfigStore.getState();
  const hid = useHidStore.getState();
  const emulation = hid.usbEmulationEnabled && !loading;
  hid.setUsbKeyboardEnabled(devices.keyboard && emulation);
  hid.setUsbMouseEnabled(
    Boolean(devices.absolute_mouse || devices.relative_mouse || devices.absolute_touch) &&
      emulation,
  );
}

function applyDeviceConfig(devices: UsbDeviceConfig) {
  useUsbDeviceConfigStore.getState().setDevices(devices);
  const settings = useSettingsStore.getState();
  const nextMouseMode = mouseModeForDevices(devices, settings.mouseMode);
  if (nextMouseMode) settings.setMouseMode(nextMouseMode);
  useUsbEpModeStore
    .getState()
    .setUsbEpMode(
      devices.mtp && !devices.audio
        ? "mtp"
        : devices.audio && !devices.mtp
          ? "uac"
          : "disabled",
    );
  applyInputGates();
}

function request(send: UsbRpcSend, method: string, params: object): Promise<unknown> {
  return new Promise((resolve, reject) => {
    send(method, params, resp => {
      if ("error" in resp) {
        reject(new Error(resp.error.data || resp.error.message || "Unknown error"));
      } else {
        resolve(resp.result);
      }
    });
  });
}

async function syncUsbDeviceConfig(send: UsbRpcSend, duringChange = false) {
  if (useUsbDeviceConfigStore.getState().loading && !duringChange) return;
  const issuedAt = currentUsbDeviceConfigEpoch();
  const devices = (await request(send, "getUsbDevices", {})) as UsbDeviceConfig;
  if (issuedAt !== currentUsbDeviceConfigEpoch()) return;
  // A drawer mounting during a mutation must not reopen the input gates or
  // publish a configuration from the middle of that mutation.
  if (useUsbDeviceConfigStore.getState().loading && !duringChange) return;
  applyDeviceConfig(devices);
}

async function changeDeviceConfig(
  send: UsbRpcSend,
  method: string,
  params: object,
  devices: UsbDeviceConfig,
  mouseMode?: string,
) {
  const store = useUsbDeviceConfigStore.getState();
  if (store.loading || useHidStore.getState().isReinitializingGadget) return;
  const previousMode = useSettingsStore.getState().mouseMode;
  bumpUsbDeviceConfigEpoch();
  store.setLoading(true);
  applyInputGates();
  if (mouseMode) useSettingsStore.getState().setMouseMode(mouseMode);

  let applied = false;
  try {
    await request(send, method, params);
    applied = true;
    // Backend configuration is synchronous. Publish the successful change
    // immediately and keep the lock until its authoritative reread completes.
    applyDeviceConfig(devices);
    await syncUsbDeviceConfig(send, true);
    if (method === "setUsbDevices") notifications.success("USB Devices updated");
  } catch (error) {
    notifications.error(`Failed to update USB devices: ${String(error)}`);
    if (!applied) useSettingsStore.getState().setMouseMode(previousMode);
    try {
      await syncUsbDeviceConfig(send, true);
    } catch (syncError) {
      notifications.error(`Failed to load USB devices: ${String(syncError)}`);
    }
  } finally {
    useUsbDeviceConfigStore.getState().setLoading(false);
    applyInputGates();
  }
}

// Every surface reads the same composition; synchronization is independent of
// which surface is currently mounted.
export function useUsbEpModeData(): UsbEpModeData {
  const usbEpMode = useUsbEpModeStore(state => state.usbEpMode);
  const setUsbEpMode = useUsbEpModeStore(state => state.setUsbEpMode);
  const audioMode = useAudioModeStore(state => state.audioMode);
  const setAudioMode = useAudioModeStore(state => state.setAudioMode);
  const forceHttp = useSettingsStore(state => state.forceHttp);
  const emulationEnabled = useHidStore(state => state.usbEmulationEnabled);
  const usbDeviceConfig = useUsbDeviceConfigStore(state => state.devices);
  const loading = useUsbDeviceConfigStore(state => state.loading);
  const loaded = useUsbDeviceConfigStore(state => state.loaded);
  const rpcDataChannel = useRTCStore(state => state.rpcDataChannel);
  const rpcReady = forceHttp || rpcDataChannel?.readyState === "open";
  const [send] = useJsonRpc();
  useEffect(applyInputGates, [emulationEnabled, loading, usbDeviceConfig]);

  useEffect(() => {
    if (!rpcReady) return;
    const issuedAt = currentUsbEmulationEpoch();
    send("getUsbEmulationState", {}, resp => {
      if ("error" in resp) {
        console.error("Failed to load USB emulation state:", resp.error);
        return;
      }
      // Dropped when the emulation switch moved on while this query was in
      // flight: the stale answer would restore `false` and gate input off.
      if (issuedAt !== currentUsbEmulationEpoch()) return;
      useHidStore.getState().setUsbEmulationEnabled(Boolean(resp.result));
      applyInputGates();
    });
    void syncUsbDeviceConfig(send).catch(error => {
      console.error("Failed to load USB devices:", error);
    });
    send("getAudioMode", {}, resp => {
      if (!("error" in resp)) setAudioMode(String(resp.result));
    });
  }, [rpcReady, send, setAudioMode]);

  const handleUsbConfigChange = useCallback(
    (devices: UsbDeviceConfig) => {
      const current = useUsbDeviceConfigStore.getState();
      if (!current.loaded || current.loading) return;
      // Apply only the fields this surface changed to the newest shared config.
      // A callback retained from an older render must not restore old pointer flags.
      const next = { ...current.devices };
      for (const key of Object.keys(devices) as (keyof UsbDeviceConfig)[]) {
        if (devices[key] !== usbDeviceConfig[key]) next[key] = devices[key];
      }
      void changeDeviceConfig(send, "setUsbDevices", { devices: next }, next);
    },
    [send, usbDeviceConfig],
  );

  const handleAudioModeChange = useCallback(
    (mode: string, reloadPage = true) => {
      send("setAudioMode", { mode }, resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to set Audio Mode: ${resp.error.data || "Unknown error"}`,
          );
          return;
        }

        setAudioMode(mode);
        // The audio mode is applied on the backend straight away; the reload only
        // exists to repaint the settings page. Callers that already asked for a
        // gadget rebuild skip it, otherwise the reload races that rebuild and the
        // fresh page reads the composition that change replaced.
        if (reloadPage) {
          notifications.success(
            `Audio Mode set to ${mode}. It takes effect after refreshing the page`,
          );
          window.location.reload();
        }
      });
    },
    [send, setAudioMode],
  );

  const handleUsbEpModeChange = useCallback(
    (newMode: string) => {
      if (useUsbDeviceConfigStore.getState().loading) return;
      setUsbEpMode(newMode);
    },
    [setUsbEpMode],
  );

  const effectiveUsbEpMode = useMemo(() => {
    if (forceHttp && usbEpMode === "uac") {
      return "disabled";
    }
    return usbEpMode;
  }, [forceHttp, usbEpMode]);

  useEffect(() => {
    if (!forceHttp || !loaded || loading) return;
    if (usbEpMode !== "uac") return;

    const nextConfig: UsbDeviceConfig = {
      ...usbDeviceConfig,
      audio: false,
      mtp: false,
    };

    handleUsbConfigChange(nextConfig);
    setUsbEpMode("disabled");
    if (audioMode !== "disabled") {
      handleAudioModeChange("disabled", false);
    }
  }, [
    forceHttp,
    loaded,
    loading,
    usbEpMode,
    usbDeviceConfig,
    handleUsbConfigChange,
    setUsbEpMode,
    audioMode,
    handleAudioModeChange,
  ]);

  const filteredUsbDeviceConfig = useMemo<UsbDeviceConfig>(() => {
    if (!forceHttp) return usbDeviceConfig;
    return {
      ...usbDeviceConfig,
      audio: false,
    };
  }, [forceHttp, usbDeviceConfig]);

  return {
    usbEpMode: effectiveUsbEpMode,
    loading: loading || !loaded,
    usbDeviceConfig: filteredUsbDeviceConfig,
    audioMode,
    onUsbEpModeChange: handleUsbEpModeChange,
    onUsbConfigChange: handleUsbConfigChange,
    onAudioModeChange: handleAudioModeChange,
  };
}

// useChangeInputMode keeps the UI's pointer mode and the gadget's registered HID
// function in step. Both halves have to move together: the mode decides which
// report the UI emits, the device set decides which function the host can see,
// and the backend silently drops a report that has no matching function.
export function useChangeInputMode(): (mode: string) => void {
  const [send] = useJsonRpc();

  return useCallback(
    (mode: string) => {
      const devices = {
        ...useUsbDeviceConfigStore.getState().devices,
        absolute_mouse: mode === "absolute",
        relative_mouse: mode === "relative",
        absolute_touch: mode === "digitizer-stylus" || mode === "touch-screen",
      };
      void changeDeviceConfig(send, "setInputMode", { mode }, devices, mode);
    },
    [send],
  );
}

export default useUsbEpModeData;
