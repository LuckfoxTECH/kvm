export interface UsbModeOption {
  value: string;
  label: string;
  displayLabel: string;
}

export const USB_MODE_OPTIONS: UsbModeOption[] = [
  {
    value: 'uac',
    label: 'UAC（USB Audio Card）',
    displayLabel: 'UAC'
  },
  {
    value: 'mtp',
    label: 'MTP（Media Transfer Protocol）',
    displayLabel: 'MTP'
  },
  {
    value: 'disabled',
    label: 'Disabled',
    displayLabel: 'Disabled'
  }
];

export interface UsbDeviceConfig {
  keyboard: boolean;
  absolute_mouse: boolean;
  relative_mouse: boolean;
  // absolute_touch is the pen/touch HID. setUsbDevices replaces the whole device
  // set, so omitting this field cleared it on every call and the gadget never got
  // a pen_touch function.
  absolute_touch: boolean;
  mass_storage: boolean;
  mtp: boolean;
  audio: boolean;
}

export const defaultUsbDeviceConfig: UsbDeviceConfig = {
  keyboard: true,
  absolute_mouse: true,
  relative_mouse: false,
  absolute_touch: false,
  mass_storage: true,
  mtp: false,
  audio: true,
};

// The backend device set is the source of truth for which pointer HID exists, but
// the UI keeps the active mode in its own persisted store. absolute_touch covers
// both the pen and the touch variant, so an already-matching mode is preserved
// instead of being reset on every reload.
export function mouseModeForDevices(
  devices: UsbDeviceConfig,
  currentMode: string,
): string | null {
  if (devices.absolute_touch) {
    return currentMode === "digitizer-stylus" ? "digitizer-stylus" : "touch-screen";
  }
  if (devices.relative_mouse) return "relative";
  if (devices.absolute_mouse) return "absolute";
  return null;
}
