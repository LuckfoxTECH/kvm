import { useCallback, useEffect, useState, useRef } from "react";
import { useResizeObserver } from "usehooks-ts";
import JMuxer from "jmuxer";

import { useRTCStore, useVideoStore, useSettingsStore } from "@/hooks/stores";

// The HTTP transport needs no signaling handshake, so a dropped stream can be
// reopened directly. Backoff doubles per failed attempt up to the cap, then the
// loop stops and lets the failure overlay offer the switch back to WebRTC.
// The windows are sized to give up inside 15s: a stall plus the first retry plus
// two failed connects is 12.5s, and a silent start is 5s + 1s + 5s.
const HTTP_CONNECT_TIMEOUT = 3000;
const HTTP_FIRST_FRAME_TIMEOUT = 5000;
const HTTP_STALL_TIMEOUT = 5000;
const HTTP_RECONNECT_BASE_DELAY = 1000;
const HTTP_RECONNECT_MAX_DELAY = 10000;
const HTTP_RECONNECT_MAX_ATTEMPTS = 2;

// The input states the device reports when its capture side has no usable HDMI
// signal. A stream that stays silent in one of them is idle on purpose, not dead.
const HDMI_FAULT_STATES = ["no_signal", "no_lock", "out_of_range"];
const isHdmiFault = () => HDMI_FAULT_STATES.includes(useVideoStore.getState().hdmiState);

export const useVideoStream = (
  videoElm: React.RefObject<HTMLVideoElement>,
  audioElm: React.RefObject<HTMLAudioElement>
) => {
  const [isPlaying, setIsPlaying] = useState(false);
  const mediaStream = useRTCStore(state => state.mediaStream);
  const peerConnectionState = useRTCStore(state => state.peerConnectionState);
  const setPeerConnectionState = useRTCStore(state => state.setPeerConnectionState);
  const forceHttp = useSettingsStore(state => state.forceHttp);
  const { setClientSize: setVideoClientSize, setSize: setVideoSize } = useVideoStore();
  const jmuxerRef = useRef<any>(null);

  const updateVideoSizeStore = useCallback((videoElm: HTMLVideoElement) => {
    setVideoClientSize(videoElm.clientWidth, videoElm.clientHeight);
    setVideoSize(videoElm.videoWidth, videoElm.videoHeight);
  }, [setVideoClientSize, setVideoSize]);

  const markAsPlaying = useCallback(() => {
    setIsPlaying(true);
    if (videoElm.current) {
      updateVideoSizeStore(videoElm.current);
    }
  }, [updateVideoSizeStore, videoElm]);

  const onVideoPlaying = useCallback(() => {
    markAsPlaying();
  }, [markAsPlaying]);

  const handlePlayClick = useCallback(() => {
    videoElm.current?.play();
  }, [videoElm]);

  const videoKeyUpHandler = useCallback((e: KeyboardEvent) => {
    if (!videoElm.current) return;
    if (e.code === "Space" && videoElm.current.paused) {
      videoElm.current.play();
    }
  }, [videoElm]);

  useResizeObserver({
    ref: videoElm as React.RefObject<HTMLElement>,
    onResize: ({ width, height }) => {
      if (width && height && videoElm.current) {
        updateVideoSizeStore(videoElm.current);
      }
    },
  });

  const addStreamToVideoElm = useCallback((mediaStream: MediaStream) => {
    if (!videoElm.current) return;
    videoElm.current.srcObject = mediaStream;
    updateVideoSizeStore(videoElm.current);
  }, [updateVideoSizeStore, videoElm]);

  const addStreamToAudioElm = useCallback((mediaStream: MediaStream) => {
    if (!audioElm.current) return;
    audioElm.current.srcObject = mediaStream;
  }, [audioElm]);

  const setupVideoEventListeners = useCallback(() => {
    const videoElmRefValue = videoElm.current;
    if (!videoElmRefValue) return;

    const abortController = new AbortController();
    const signal = abortController.signal;

    videoElmRefValue.addEventListener("keyup", videoKeyUpHandler, { signal });
    videoElmRefValue.addEventListener("playing", onVideoPlaying, { signal });
    videoElmRefValue.addEventListener("play", onVideoPlaying, { signal });

    return () => abortController.abort();
  }, [onVideoPlaying, videoKeyUpHandler, videoElm]);

  useEffect(() => {
    if (videoElm.current) updateVideoSizeStore(videoElm.current);
  }, [updateVideoSizeStore]);

  useEffect(() => {
    if (!mediaStream || forceHttp) {
      if (forceHttp) {
        if (videoElm.current?.srcObject) {
          videoElm.current.srcObject = null;
        }
        if (audioElm.current?.srcObject) {
          audioElm.current.srcObject = null;
        }
      }
      return;
    }
    addStreamToVideoElm(mediaStream);
    addStreamToAudioElm(mediaStream);
  }, [mediaStream, addStreamToVideoElm, addStreamToAudioElm, forceHttp, videoElm, audioElm]);

  useEffect(() => {
    if (!forceHttp || !videoElm.current) return;

    const videoNode = videoElm.current;
    console.log('[forceHttp] Setting up HTTP video stream');

    if (jmuxerRef.current) {
      console.log('[forceHttp] Destroying previous JMuxer instance');
      jmuxerRef.current.destroy();
      jmuxerRef.current = null;
    }

    if (videoNode.srcObject) {
      console.log('[forceHttp] Clearing video srcObject');
      videoNode.srcObject = null;
    }
    if (audioElm.current?.srcObject) {
      console.log('[forceHttp] Clearing audio srcObject');
      audioElm.current.srcObject = null;
    }

    console.log('[forceHttp] Creating new JMuxer instance');
    // A single JMuxer instance spans every reconnect attempt: the avcC segment it
    // derived stays valid while the device encoder config does not change, so a
    // resumed stream only has to wait for the next key frame instead of a new
    // init segment.
    jmuxerRef.current = new JMuxer({
      node: videoNode,
      mode: 'video',
      flushingTime: 0,
      fps: 60,
      debug: false
    });

    markAsPlaying();
    setPeerConnectionState("connecting");

    // HTTP mode has no ICE to renegotiate and no data channel to reopen, so the
    // stream reader itself owns the reconnect loop. The effect lifetime signal
    // stops all of it on transport switch or unmount.
    const lifecycle = new AbortController();
    let attemptAbort: AbortController | null = null;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;

    const sleep = (ms: number) => new Promise<void>(resolve => {
      retryTimer = setTimeout(resolve, ms);
    });

    // Runs one stream attempt and reports whether it delivered any frame, which
    // is what separates "device never reachable" from "device dropped us".
    const runAttempt = async (signal: AbortSignal): Promise<boolean> => {
      if (signal.aborted) return false;

      let receivedFrames = false;
      let lastDataAt = Date.now();
      let abortReason = "";

      // The device flushes the response headers before it has a single frame, so a
      // silent socket means either an idle encoder or a dead one. Two bounded waits
      // keep that from hanging the loading overlay: a start-up window until the
      // first frame, then a stall window between frames.
      const startedAt = Date.now();
      const watchdog = setInterval(() => {
        if (!receivedFrames) {
          // A reachable device that reports an HDMI fault is silent on purpose. The
          // HDMI overlay already explains the missing picture, so report the
          // connection as up on the first status poll instead of holding the
          // loading overlay for the whole first-frame window.
          if (isHdmiFault()) {
            setPeerConnectionState("connected");
            return;
          }
          if (Date.now() - startedAt <= HTTP_FIRST_FRAME_TIMEOUT) return;
          abortReason = `no first frame within ${HTTP_FIRST_FRAME_TIMEOUT}ms`;
          console.error('[forceHttp] Stream watchdog triggered (', abortReason, ')');
          attemptAbort?.abort();
          return;
        }
        if (Date.now() - lastDataAt <= HTTP_STALL_TIMEOUT) return;
        abortReason = `no data for ${HTTP_STALL_TIMEOUT}ms`;
        console.error('[forceHttp] Stream watchdog triggered (', abortReason, ')');
        attemptAbort?.abort();
      }, 1000);

      // The abort listener has to outlive the fetch call: once the headers are in,
      // the body read is where a silently dead socket blocks forever, and aborting
      // the fetch signal is the only thing that unblocks reader.read().
      const fetchController = new AbortController();
      const abortFetch = () => fetchController.abort();
      signal.addEventListener("abort", abortFetch, { once: true });

      try {
        const connectTimer = setTimeout(() => {
          abortReason = `no response within ${HTTP_CONNECT_TIMEOUT}ms`;
          fetchController.abort();
        }, HTTP_CONNECT_TIMEOUT);

        let response: Response;
        try {
          response = await fetch('/video/stream', { signal: fetchController.signal });
        } finally {
          clearTimeout(connectTimer);
        }

        if (!response.ok) {
          console.error('[forceHttp] Response not OK:', response.status, response.statusText);
          return false;
        }

        const reader = response.body?.getReader();
        if (!reader) {
          console.error('[forceHttp] No reader available from response body');
          return false;
        }

        let frameCount = 0;
        while (true) {
          const { done, value } = await reader.read();
          if (done) {
            console.log('[forceHttp] Stream ended, total frames:', frameCount);
            break;
          }
          if (!value) continue;

          lastDataAt = Date.now();
          frameCount++;
          if (!receivedFrames) {
            receivedFrames = true;
            console.log('[forceHttp] First frame received, size:', value.length);
            setPeerConnectionState("connected");
          }
          jmuxerRef.current?.feed({ video: value });
        }

        return receivedFrames;
      } catch (error: any) {
        // An aborted attempt is either a watchdog trip, a reconnect or a cleanup;
        // none of them is worth a stack trace.
        if (error?.name !== 'AbortError') {
          console.error('[forceHttp] Stream attempt failed:', error);
        } else if (abortReason) {
          console.error('[forceHttp] Stream attempt aborted:', abortReason);
        }
        return receivedFrames;
      } finally {
        signal.removeEventListener("abort", abortFetch);
        clearInterval(watchdog);
      }
    };

    const runReconnectLoop = async () => {
      let consecutiveFailures = 0;

      while (!lifecycle.signal.aborted) {
        attemptAbort = new AbortController();
        const abortAttempt = () => attemptAbort?.abort();
        lifecycle.signal.addEventListener("abort", abortAttempt, { once: true });
        // The signal may already be aborted between the loop check and the
        // listener registration, in which case no abort event is coming.
        if (lifecycle.signal.aborted) attemptAbort.abort();

        const receivedFrames = await runAttempt(attemptAbort.signal);
        lifecycle.signal.removeEventListener("abort", abortAttempt);

        if (lifecycle.signal.aborted) return;

        // A stream that worked and then dropped restarts at once; only attempts
        // that never delivered a frame count towards giving up.
        consecutiveFailures = receivedFrames ? 0 : consecutiveFailures + 1;

        if (consecutiveFailures >= HTTP_RECONNECT_MAX_ATTEMPTS) {
          console.error('[forceHttp] Giving up after', consecutiveFailures, 'failed attempt(s)');
          // Leave "failed" in the store so the overlay can offer the transport switch.
          setPeerConnectionState("failed");
          return;
        }

        const delay = Math.min(
          HTTP_RECONNECT_BASE_DELAY * 2 ** (consecutiveFailures - 1),
          HTTP_RECONNECT_MAX_DELAY,
        );
        console.log('[forceHttp] Reconnecting in', delay, 'ms after', consecutiveFailures, 'failure(s)');
        setPeerConnectionState("connecting");
        await sleep(delay);
      }
    };

    void runReconnectLoop();

    return () => {
      lifecycle.abort();
      attemptAbort?.abort();
      if (retryTimer) clearTimeout(retryTimer);
      if (jmuxerRef.current) {
        jmuxerRef.current.destroy();
        jmuxerRef.current = null;
      }
    };
  }, [forceHttp, videoElm, audioElm, markAsPlaying, setPeerConnectionState]);

  return {
    isPlaying,
    peerConnectionState,
    onVideoPlaying,
    handlePlayClick,
    setupVideoEventListeners,
  };
};
