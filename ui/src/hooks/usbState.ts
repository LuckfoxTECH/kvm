// Helpers for the UDC state string returned by /sys/class/udc/<udc>/state.
//
// The kernel renders that file with usb_state_string() (drivers/usb/common/common.c),
// which can return nine values:
//   not attached, attached, powered, reconnecting, unauthenticated,
//   default, addressed, configured, suspended
// and the literal "UNKNOWN" when the enum value is out of range.
//
// Only "not attached" (and the unknown fallbacks) mean the device is off the bus.
// Every other value describes a normal enumeration stage, so none of them may be
// reported to the user as a disconnected device.

export const USB_STATE_NOT_ATTACHED = "not attached";
export const USB_STATE_UNKNOWN = "unknown";

function normalize(usbState: string | undefined | null): string {
  return (usbState ?? "").trim().toLowerCase();
}

// isUsbUsable reports whether the gadget is on the bus and able to carry traffic.
// It mirrors the backend rule in usb.go usbReadyForHidReports() so the UI and the
// HID write path never disagree about whether the link is up.
export function isUsbUsable(usbState: string | undefined | null): boolean {
  const state = normalize(usbState);
  return state !== "" && state !== USB_STATE_NOT_ATTACHED && state !== USB_STATE_UNKNOWN;
}

// isUsbConfigured reports whether the host has completed SET_CONFIGURATION, which
// is the only state that guarantees the endpoints accept reports.
export function isUsbConfigured(usbState: string | undefined | null): boolean {
  return normalize(usbState) === "configured";
}

// usbStateLabel turns a kernel state into a human readable badge. Unknown strings
// are shown verbatim instead of falling back to "Not Attached": that fallback used
// to label the normal powered/reconnecting stages as a broken link.
export function usbStateLabel(usbState: string | undefined | null): string {
  switch (normalize(usbState)) {
    case "configured":
      return "Connected";
    case "addressed":
      return "Addressed";
    case "powered":
      return "Powered";
    case "attached":
      return "Attached";
    case "reconnecting":
      return "Reconnecting";
    case "unauthenticated":
      return "Unauthenticated";
    case "default":
      return "Default";
    case "suspended":
      return "Suspended";
    case USB_STATE_NOT_ATTACHED:
      return "Not Attached";
    case USB_STATE_UNKNOWN:
    case "":
      return "Unknown";
    default:
      return String(usbState);
  }
}
