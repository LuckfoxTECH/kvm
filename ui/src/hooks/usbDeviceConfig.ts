import { create } from "zustand";

import {
  defaultUsbDeviceConfig,
  type UsbDeviceConfig,
} from "@/layout/components_bottom/usbepmode/usbModeOptions";

interface UsbDeviceConfigState {
  devices: UsbDeviceConfig;
  loaded: boolean;
  loading: boolean;
  setDevices: (devices: UsbDeviceConfig) => void;
  setLoading: (loading: boolean) => void;
}

// The composition and mutation lock outlive USB drawers. Input mode changes
// must synchronize the same state even when no drawer has ever been opened.
export const useUsbDeviceConfigStore = create<UsbDeviceConfigState>(set => ({
  devices: { ...defaultUsbDeviceConfig },
  loaded: false,
  loading: false,
  setDevices: devices => set({ devices, loaded: true }),
  setLoading: loading => set({ loading }),
}));
