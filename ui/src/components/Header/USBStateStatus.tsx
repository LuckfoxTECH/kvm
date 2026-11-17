import React from "react";

import { cx } from "@/cva.config";
import KeyboardAndMouseConnectedIcon from "@/assets/keyboard-and-mouse-connected.png";
import LoadingSpinner from "@components/LoadingSpinner";
import StatusCard from "@components/Header/StatusCards";
import { HidState } from "@/hooks/stores";
import { isUsbConfigured, isUsbUsable, usbStateLabel } from "@/hooks/usbState";

type USBStates = HidState["usbState"];

interface StatusVisual {
  icon: React.FC<{ className: string | undefined }>;
  iconClassName: string;
  statusIndicatorClassName: string;
}

// Only the markup lives here. Which state belongs to which group is decided by
// hooks/usbState.ts, so this card and the bottom bar badge cannot drift apart -
// they used to disagree on "default", which the kernel reports while an
// enumeration is in progress and which this card showed as disconnected.
const connectedVisual: StatusVisual = {
  icon: ({ className }) => (
    <img className={cx(className)} src={KeyboardAndMouseConnectedIcon} alt="" />
  ),
  iconClassName: "h-5 w-5 shrink-0",
  statusIndicatorClassName: "bg-green-500 border-green-600",
};

const connectingVisual: StatusVisual = {
  icon: ({ className }) => <LoadingSpinner className={cx(className)} />,
  iconClassName: "h-5 w-5 text-blue-500",
  statusIndicatorClassName: "bg-slate-300 border-slate-400",
};

const suspendedVisual: StatusVisual = {
  icon: ({ className }) => (
    <img className={cx(className)} src={KeyboardAndMouseConnectedIcon} alt="" />
  ),
  iconClassName: "h-5 w-5 opacity-50 grayscale filter",
  statusIndicatorClassName: "bg-green-500 border-green-600",
};

const disconnectedVisual: StatusVisual = {
  icon: ({ className }) => (
    <img className={cx(className)} src={KeyboardAndMouseConnectedIcon} alt="" />
  ),
  iconClassName: "h-5 w-5 opacity-50 grayscale filter",
  statusIndicatorClassName: "bg-slate-300 border-slate-400",
};

function visualFor(state: USBStates): StatusVisual {
  // Order matters: a configured gadget is the only one carrying traffic, and a
  // suspended link is still on the bus but idles with its own green indicator.
  if (isUsbConfigured(state)) return connectedVisual;
  if (state === "suspended") return suspendedVisual;
  if (isUsbUsable(state)) return connectingVisual;
  return disconnectedVisual;
}

export default function USBStateStatus({
  state,
  peerConnectionState,
}: {
  state: USBStates;
  peerConnectionState?: RTCPeerConnectionState | null;
}) {
  // If the peer connection is not connected, show the USB cable as disconnected
  if (peerConnectionState !== "connected") {
    return <StatusCard title="USB" status="Disconnected" {...disconnectedVisual} />;
  }

  return <StatusCard title="USB" status={usbStateLabel(state)} {...visualFor(state)} />;
}
