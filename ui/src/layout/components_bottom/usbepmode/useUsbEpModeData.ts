import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { useAudioModeStore, useHidStore, useSettingsStore, useUsbEpModeStore } from "@/hooks/stores";
import { useJsonRpc } from "@/hooks/useJsonRpc";
import { bumpUsbDeviceConfigEpoch, currentUsbDeviceConfigEpoch, currentUsbEmulationEpoch } from "@/hooks/usbStateEpoch";
import notifications from "@/notifications";

import { UsbDeviceConfig, defaultUsbDeviceConfig, mouseModeForDevices } from "./usbModeOptions";

export interface UsbEpModeData {
  usbEpMode: string;
  loading: boolean;
  usbDeviceConfig: UsbDeviceConfig;
  audioMode: string;
  onUsbEpModeChange: (mode: string) => void;
  onUsbConfigChange: (devices: UsbDeviceConfig) => void;
  onAudioModeChange: (mode: string, reloadPage?: boolean) => void;
}

// requestDeviceConfigSync lets a sibling hook ask the authoritative device query
// to re-run. useChangeInputMode rewrites the composition through setInputMode,
// which does not go through handleUsbConfigChange, and useUsbEpModeData is kept
// alive for the bar's lifetime, so this is populated for as long as the UI lives.
let requestDeviceConfigSync: (() => void) | null = null;

// useUsbEpModeData owns the USB endpoint mode state that used to live inside the
// UsbEpModeSelect container. The bottom bar needs it for the USB drawer, and the
// state must be synced even while that drawer is closed, so the caller keeps one
// instance alive for the bar's lifetime instead of inside the popover panel.
export function useUsbEpModeData(): UsbEpModeData {
  const usbEpMode = useUsbEpModeStore(state => state.usbEpMode);
  const setUsbEpMode = useUsbEpModeStore(state => state.setUsbEpMode);
  const audioMode = useAudioModeStore(state => state.audioMode);
  const setAudioMode = useAudioModeStore(state => state.setAudioMode);
  const forceHttp = useSettingsStore(state => state.forceHttp);
  const setMouseMode = useSettingsStore(state => state.setMouseMode);
  const setUsbKeyboardEnabled = useHidStore(state => state.setUsbKeyboardEnabled);
  const setUsbMouseEnabled = useHidStore(state => state.setUsbMouseEnabled);
  const setUsbEmulationEnabled = useHidStore(state => state.setUsbEmulationEnabled);
  const emulationEnabled = useHidStore(state => state.usbEmulationEnabled);

  // Latest authoritative values, so the input gates can be recomputed from
  // either side (device config reread, or the emulation switch) without
  // depending on the other one's render order.
  const deviceConfigRef = useRef<UsbDeviceConfig>(defaultUsbDeviceConfig);
  const emulationRef = useRef(true);

  // The input handlers read these flags to stop capturing keyboard/mouse events
  // while the matching HID interface is not attached. Without them a disabled
  // interface keeps receiving reports, and a fully stopped gadget swallows every
  // report while the host still sees a pointer it cannot move.
  const applyInputGates = useCallback(() => {
    const config = deviceConfigRef.current;
    const emulation = emulationRef.current;
    setUsbKeyboardEnabled(Boolean(config.keyboard) && emulation);
    // absolute_touch is a pointer too. Leaving it out left usbMouseEnabled false
    // for the touch and pen modes, so every touch handler returned at its first
    // line and nothing was ever sent to the gadget.
    setUsbMouseEnabled(
      Boolean(config.absolute_mouse || config.relative_mouse || config.absolute_touch) &&
        emulation,
    );
  }, [setUsbKeyboardEnabled, setUsbMouseEnabled]);

  // Emulation off means the gadget is detached: there is no HID interface left to
  // send to, so local capture stops as well. One switch, both effects, and it
  // does not matter which component flipped it.
  useEffect(() => {
    emulationRef.current = emulationEnabled;
    applyInputGates();
  }, [emulationEnabled, applyInputGates]);
  const [send] = useJsonRpc();
  const [loading, setLoading] = useState(false);
  const [usbDeviceConfig, setUsbDeviceConfig] = useState<UsbDeviceConfig>(defaultUsbDeviceConfig);

  const syncUsbDeviceConfig = useCallback(() => {
    const issuedAt = currentUsbDeviceConfigEpoch();
    send("getUsbDevices", {}, resp => {
      if ("error" in resp) {
        console.error("Failed to load USB devices:", resp.error);
        notifications.error(
          `Failed to load USB devices: ${resp.error.data || "Unknown error"}`,
        );
      } else {
        // Dropped when a device change started after this query: its answer
        // describes the composition that change replaced, and applying it
        // would rewrite deviceConfigRef and reopen the input gates mid-flight.
        if (issuedAt !== currentUsbDeviceConfigEpoch()) return;
        const usbConfigState = resp.result as UsbDeviceConfig;
        setUsbDeviceConfig(usbConfigState);
        deviceConfigRef.current = usbConfigState;
        applyInputGates();
        if (usbConfigState.mtp && !usbConfigState.audio) {
          setUsbEpMode("mtp");
        } else if (usbConfigState.audio && !usbConfigState.mtp) {
          setUsbEpMode("uac");
        } else {
          setUsbEpMode("disabled");
        }
        // Pin the pointer mode to the device set the backend actually built.
        // mouseMode is persisted separately, so a restored "absolute" kept
        // emitting pointer reports while only a pen/touch HID existed.
        const nextMouseMode = mouseModeForDevices(
          usbConfigState,
          useSettingsStore.getState().mouseMode,
        );
        if (nextMouseMode) setMouseMode(nextMouseMode);
      }
    });
  }, [applyInputGates, send, setMouseMode, setUsbEpMode]);

  // Publish the reread so useChangeInputMode can reach it: the pointer-mode
  // switch rewrites the device set without passing through handleUsbConfigChange.
  useEffect(() => {
    requestDeviceConfigSync = syncUsbDeviceConfig;
    return () => {
      if (requestDeviceConfigSync === syncUsbDeviceConfig) requestDeviceConfigSync = null;
    };
  }, [syncUsbDeviceConfig]);

  // The emulation switch detaches the whole gadget, so it gates input capture as
  // well. Read it once on mount: useUsbEpModeData is kept alive for the bar's
  // lifetime, so the flag is authoritative even while the drawer is closed.
  useEffect(() => {
    const issuedAt = currentUsbEmulationEpoch();
    send("getUsbEmulationState", {}, resp => {
      if ("error" in resp) {
        console.error("Failed to load USB emulation state:", resp.error);
        return;
      }
      // Dropped when the emulation switch moved on while this query was in
      // flight: the stale answer would restore `false` and gate input off.
      if (issuedAt !== currentUsbEmulationEpoch()) return;
      setUsbEmulationEnabled(Boolean(resp.result));
    });
    // The pointer mode lives in the UI's persisted settings while the device set
    // lives in the config, so a reload restores a stale mode: the gadget only
    // built a pen/touch digitizer, yet the UI kept reporting as an absolute
    // mouse and every report was dropped as "HID device not configured".
    // Nothing else read the device set on mount, so the mismatch survived until
    // the user happened to change a device.
    syncUsbDeviceConfig();
  }, [send, setUsbEmulationEnabled, syncUsbDeviceConfig]);

  const handleUsbConfigChange = useCallback(
    (devices: UsbDeviceConfig) => {
      // Bump before the request so a device query still in flight is stale by
      // definition: it cannot describe the composition this change sets.
      bumpUsbDeviceConfigEpoch();
      setLoading(true);
      // Every device change rebuilds the gadget, which destroys and recreates the
      // hidg nodes even when the HID interfaces themselves stay enabled. Reports
      // captured during that window hit a node that is already gone, so suspend
      // capture for all changes rather than only for the input ones.
      setUsbKeyboardEnabled(false);
      setUsbMouseEnabled(false);
      send("setUsbDevices", { devices }, async resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to set usb devices: ${resp.error.data || "Unknown error"}`,
          );
          setLoading(false);
          // Nothing was applied, so the gates were suspended for a change that
          // never happened. The backstop is a reread rather than an assumption:
          // it runs after the bump above, so its answer is the current one.
          syncUsbDeviceConfig();
          return;
        }
        await new Promise(resolve => setTimeout(resolve, 2000));
        setLoading(false);
        syncUsbDeviceConfig();
        notifications.success(`USB Devices updated`);
      });
    },
    [send, syncUsbDeviceConfig, usbDeviceConfig, setUsbKeyboardEnabled, setUsbMouseEnabled],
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
          notifications.success(`Audio Mode set to ${mode}. It takes effect after refreshing the page`);
          window.location.reload();
        }
      });
    },
    [send, setAudioMode],
  );

  const handleUsbEpModeChange = useCallback(
    (newMode: string) => {
      setUsbEpMode(newMode);
    },
    [setUsbEpMode],
  );

  useEffect(() => {
    syncUsbDeviceConfig();

    send("getAudioMode", {}, resp => {
      if ("error" in resp) return;
      setAudioMode(String(resp.result));
    });
  }, [syncUsbDeviceConfig, send, setAudioMode]);

  const effectiveUsbEpMode = useMemo(() => {
    if (forceHttp && usbEpMode === "uac") {
      return "disabled";
    }
    return usbEpMode;
  }, [forceHttp, usbEpMode]);

  useEffect(() => {
    if (!forceHttp) return;
    if (usbEpMode !== "uac") return;

    const nextConfig: UsbDeviceConfig = {
      ...usbDeviceConfig,
      audio: false,
      mtp: false,
    };

    handleUsbConfigChange(nextConfig);
    setUsbEpMode("disabled");
    if (audioMode !== "disabled") {
      handleAudioModeChange("disabled");
    }
  }, [forceHttp, usbEpMode, usbDeviceConfig, handleUsbConfigChange, setUsbEpMode, audioMode, handleAudioModeChange]);

  const filteredUsbDeviceConfig = useMemo<UsbDeviceConfig>(() => {
    if (!forceHttp) return usbDeviceConfig;
    return {
      ...usbDeviceConfig,
      audio: false,
    };
  }, [forceHttp, usbDeviceConfig]);

  return {
    usbEpMode: effectiveUsbEpMode,
    loading,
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
  const setMouseMode = useSettingsStore(state => state.setMouseMode);
  const setUsbKeyboardEnabled = useHidStore(state => state.setUsbKeyboardEnabled);
  const setUsbMouseEnabled = useHidStore(state => state.setUsbMouseEnabled);

  return useCallback(
    (mode: string) => {
      const previousMode = useSettingsStore.getState().mouseMode;
      setMouseMode(mode);

      // setInputMode rewrites the device composition and rebuilds the gadget, so
      // the hidg nodes are destroyed before the new ones appear. Void any device
      // query already in flight and suspend capture for the rebuild: a report sent
      // through a node that is gone is silently dropped.
      bumpUsbDeviceConfigEpoch();
      setUsbKeyboardEnabled(false);
      setUsbMouseEnabled(false);

      send("setInputMode", { mode }, async resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to set input mode: ${resp.error.data || "Unknown error"}`,
          );
          // Nothing was applied, so put the UI back on the mode it came from and
          // let the reread below rebuild the gates from the set that still holds.
          setMouseMode(previousMode);
        } else {
          // The rebuild takes about as long as a device change does; waiting keeps
          // the reread from reading the composition that is on its way out.
          await new Promise(resolve => setTimeout(resolve, 2000));
        }
        requestDeviceConfigSync?.();
      });
    },
    [send, setMouseMode, setUsbKeyboardEnabled, setUsbMouseEnabled],
  );
}

export default useUsbEpModeData;
