import React from "react";
import { useReactAt } from "i18n-auto-extractor/react";
import UsbSVG from "@assets/second/usb.svg?react";
import Usb2SVG from "@assets/second/usb2.svg?react";

import { StatusPanel } from "@/layout/core/bar_bottom/StatusPanel";
import { useHidStore } from "@/hooks/stores";
import { useUsbDeviceConfigStore } from "@/hooks/usbDeviceConfig";
import { isUsbConfigured, isUsbUsable, usbStateLabel } from "@/hooks/usbState";
import UsbFunctionsPanel from "@/layout/components_bottom/usbepmode/UsbFunctionsPanel";
import UsbModeOptionsPanel from "@/layout/components_bottom/usbepmode/UsbModeOptionsPanel";
import type { UsbDeviceConfig } from "@/layout/components_bottom/usbepmode/usbModeOptions";

export interface UsbDrawerPanelProps {
  usbState: string;
  usbEpMode: string;
  usbDeviceConfig: UsbDeviceConfig;
  audioMode: string;
  onUsbEpModeChange: (mode: string) => void;
  onUsbConfigChange: (devices: UsbDeviceConfig) => void;
  onAudioModeChange: (mode: string) => void;
}

// UsbDrawerPanel is the drawer behind the USB button: gadget state on top, then
// the shared USB body (reinitialize, emulation switches) and finally the
// extended choices.
export default function UsbDrawerPanel({
  usbState,
  usbEpMode,
  usbDeviceConfig,
  audioMode,
  onUsbEpModeChange,
  onUsbConfigChange,
  onAudioModeChange,
}: UsbDrawerPanelProps) {
  const { $at } = useReactAt();
  const emulationEnabled = useHidStore(state => state.usbEmulationEnabled);
  const loading = useUsbDeviceConfigStore(state => state.loading || !state.loaded);

  // The icon tracks whether the device is on the bus at all, while the badge tone
  // stays strict: only a fully configured gadget counts as a healthy link.
  const usable = isUsbUsable(usbState);
  const configured = isUsbConfigured(usbState);

  return (
    <StatusPanel
      icon={
        !emulationEnabled ? (
          <UsbSVG fontSize={14} style={{ color: "rgba(250, 173, 20, 1)" }} />
        ) : usable ? (
          <Usb2SVG fontSize={14} />
        ) : (
          <UsbSVG fontSize={14} />
        )
      }
      title={$at("USB")}
      badge={
        !emulationEnabled
          ? { text: $at("Not started"), tone: "warn" }
          : { text: $at(usbStateLabel(usbState)), tone: configured ? "ok" : "idle" }
      }
      minWidth={240}
    >
      <UsbFunctionsPanel
        dim={loading}
        extended={
          <UsbModeOptionsPanel
            usbEpMode={usbEpMode}
            usbDeviceConfig={usbDeviceConfig}
            audioMode={audioMode}
            onUsbEpModeChange={onUsbEpModeChange}
            onUsbConfigChange={onUsbConfigChange}
            onAudioModeChange={onAudioModeChange}
          />
        }
      />
    </StatusPanel>
  );
}
