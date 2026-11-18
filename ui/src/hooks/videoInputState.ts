import { useVideoStore, type VideoState } from "@/hooks/stores";

let revision = 0;
export const getVideoInputStateRevision = () => revision;

export function invalidateVideoInputState() {
  revision++;
  useVideoStore.setState({ hdmiState: "unknown", inputWidth: 0, inputHeight: 0, inputFps: 0 });
}

// Shape of the device's VideoInputState struct (video.go). Both the
// "videoInputState" event and the getVideoState RPC carry the same payload.
export interface VideoInputStatePayload {
  ready?: boolean;
  error?: "no_signal" | "no_lock" | "out_of_range";
  width?: number;
  height?: number;
  frame_per_second?: number;
}

// applyVideoInputState feeds one device payload into the video store. The store
// keeps the connection state and the source timings apart: the timings are the
// HDMI input and must be shown as unknown while nothing is connected, whereas
// hdmiState still tracks "connecting" so the UI can keep polling.
export function applyVideoInputState(
  payload: VideoInputStatePayload | undefined,
  setHdmiState: VideoState["setHdmiState"],
  setVideoInput: VideoState["setVideoInput"],
) {
  if (!payload) return;
  revision++;
  setHdmiState(payload as Parameters<VideoState["setHdmiState"]>[0]);
  setVideoInput({
    width: payload.ready ? payload.width ?? 0 : 0,
    height: payload.ready ? payload.height ?? 0 : 0,
    fps: payload.ready ? payload.frame_per_second ?? 0 : 0,
  });
}
