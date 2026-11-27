import { useReactAt } from "i18n-auto-extractor/react";
import { useEffect, useRef, useState } from "react";
import { LuCheck, LuUpload, LuX } from "react-icons/lu";
import { Button as AntdButton } from "antd";
import { isMobile } from "react-device-detect";

import { useJsonRpc } from "@/hooks/useJsonRpc";
import { useRTCStore } from "@/hooks/stores";
import notifications from "@/notifications";
import { DEVICE_API } from "@/ui.config";
import { isOnDevice } from "@/main";
import Card from "@components/Card";
import { cx } from "@/cva.config";
import { formatters } from "@/utils";
import { text_primary_color } from "@/layout/theme_color";

import { uploadStartErrorMessage } from "./uploadErrorMessage";

import UploadSvg from "@/assets/second/upload.svg?react";

// parseUploadErrorMessage prefers the message the device put in the response body:
// the upload routes answer a refused body with a JSON error that names the medium
// and the space left on it.
function parseUploadErrorMessage(xhr: XMLHttpRequest, fallback: string): string {
  try {
    const parsed = JSON.parse(xhr.responseText) as { error?: string };
    if (parsed?.error) return parsed.error;
  } catch {
    // The body is not the JSON error shape, fall back to the status text.
  }
  return fallback || `HTTP ${xhr.status}`;
}


export function FileUploader({
                              onBack,
                              incompleteFileName,
                              media,
                              accept,
                             }: {
  onBack: () => void;
  incompleteFileName?: string;
  media?: string;
  accept?: string;
})
{
  const { $at }= useReactAt();
  const [uploadState, setUploadState] = useState<"idle" | "uploading" | "success">(
    "idle",
  );
  const [uploadProgress, setUploadProgress] = useState(0);
  const [uploadedFileName, setUploadedFileName] = useState<string | null>(null);
  const [uploadedFileSize, setUploadedFileSize] = useState<number | null>(null);
  const [uploadSpeed, setUploadSpeed] = useState<number | null>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const [uploadError, setUploadError] = useState<string | null>(null);
  // spaceConfirm holds a file that only fits by eating the reserve the system keeps
  // for itself. Nothing is streamed until the user accepts that trade-off.
  const [spaceConfirm, setSpaceConfirm] = useState<{
    file: File;
    bytesFree: number;
    bytesAvail: number;
  } | null>(null);
  // spaceNotice warns that the upload will leave little room, and does not block.
  const [spaceNotice, setSpaceNotice] = useState<string | null>(null);

  const [send] = useJsonRpc();
  const rtcDataChannelRef = useRef<RTCDataChannel | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const xhrRef = useRef<XMLHttpRequest | null>(null);

  const validateSelectedFile = (file: File) => {
    if (!accept) return null;
    const allowedExts = accept
      .split(",")
      .map(s => s.trim().toLowerCase())
      .filter(s => s.startsWith("."));
    if (allowedExts.length === 0) return null;
    const lowerName = file.name.toLowerCase();
    if (allowedExts.some(ext => lowerName.endsWith(ext))) return null;
    return $at("Only {{types}} files are supported").replace(
      "{{types}}",
      allowedExts.join(", "),
    );
  };

  useEffect(() => {
    const ref = rtcDataChannelRef.current;
    return () => {
      if (ref) {
        ref.onopen = null;
        ref.onerror = null;
        ref.onmessage = null;
        ref.onclose = null;
        ref.close();
      }
      if (xhrRef.current) {
        xhrRef.current.abort();
      }
    };
  }, []);

  function handleWebRTCUpload(
    file: File,
    alreadyUploadedBytes: number,
    dataChannel: string,
  ) {
    const rtcDataChannel = useRTCStore
      .getState()
      .peerConnection?.createDataChannel(dataChannel);

    if (!rtcDataChannel) {
      console.error("Failed to create data channel for file upload");
      notifications.error("Failed to create data channel for file upload");
      setUploadState("idle");
      console.log("Upload state set to 'idle'");

      return;
    }

    rtcDataChannelRef.current = rtcDataChannel;

    const lowWaterMark = 256 * 1024;
    const highWaterMark = 1 * 1024 * 1024;
    rtcDataChannel.bufferedAmountLowThreshold = lowWaterMark;

    let lastUploadedBytes = alreadyUploadedBytes;
    let lastUpdateTime = Date.now();
    const speedHistory: number[] = [];

    rtcDataChannel.onmessage = e => {
      try {
        const { AlreadyUploadedBytes, Size } = JSON.parse(e.data) as {
          AlreadyUploadedBytes: number;
          Size: number;
        };

        const now = Date.now();
        const timeDiff = (now - lastUpdateTime) / 1000; // in seconds
        const bytesDiff = AlreadyUploadedBytes - lastUploadedBytes;

        if (timeDiff > 0) {
          const instantSpeed = bytesDiff / timeDiff; // bytes per second

          // Add to speed history, keeping last 5 readings
          speedHistory.push(instantSpeed);
          if (speedHistory.length > 5) {
            speedHistory.shift();
          }

          // Calculate average speed
          const averageSpeed =
            speedHistory.reduce((a, b) => a + b, 0) / speedHistory.length;

          setUploadSpeed(averageSpeed);
          setUploadProgress((AlreadyUploadedBytes / Size) * 100);
        }

        lastUploadedBytes = AlreadyUploadedBytes;
        lastUpdateTime = now;
      } catch (e) {
        console.error("Error processing RTC Data channel message:", e);
      }
    };

    rtcDataChannel.onopen = () => {
      let pauseSending = false; // Pause sending when the buffered amount is high
      const chunkSize = 4 * 1024; // 4KB chunks

      let offset = alreadyUploadedBytes;
      const sendNextChunk = () => {
        if (offset >= file.size) {
          rtcDataChannel.close();
          setUploadState("success");
          return;
        }

        if (pauseSending) return;

        const chunk = file.slice(offset, offset + chunkSize);
        chunk.arrayBuffer().then(buffer => {
          rtcDataChannel.send(buffer);

          if (rtcDataChannel.bufferedAmount >= highWaterMark) {
            pauseSending = true;
          }

          offset += buffer.byteLength;
          console.log(`Chunk sent: ${offset} / ${file.size} bytes`);
          sendNextChunk();
        });
      };

      sendNextChunk();
      rtcDataChannel.onbufferedamountlow = () => {
        console.log("RTC Data channel buffered amount low");
        pauseSending = false; // Now the data channel is ready to send more data
        sendNextChunk();
      };
    };

    rtcDataChannel.onerror = error => {
      console.error("RTC Data channel error:", error);
      notifications.error(`Upload failed: ${error}`);
      setUploadState("idle");
      console.log("Upload state set to 'idle'");
    };
  }

  const startUpload = (file: File, allowLowSpace: boolean) => {
    setSpaceConfirm(null);
    setUploadState("uploading");

    const method = media === "sd" ? "startSDStorageFileUpload" : "startStorageFileUpload";
    send(method, { filename: file.name, size: file.size, allowLowSpace }, resp => {
      console.log(`${method} response:`, resp);
      if ("error" in resp) {
        console.error("Upload error:", resp.error.message);
        setUploadError(uploadStartErrorMessage(resp.error, $at));
        setUploadState("idle");
        console.log("Upload state set to 'idle'");
        return;
      }

      const { alreadyUploadedBytes, dataChannel } = resp.result as {
        alreadyUploadedBytes: number;
        dataChannel: string;
      };

      console.log(
        `Already uploaded bytes: ${alreadyUploadedBytes}, Data channel: ${dataChannel}`,
      );

      if (isOnDevice) {
        handleHttpUpload(file, alreadyUploadedBytes, dataChannel);
      } else {
        handleWebRTCUpload(file, alreadyUploadedBytes, dataChannel);
      }
    });
  };

  // The device is the only side that knows what is left on the target medium, and
  // it reports the eMMC share folder and the SD card separately. Three answers are
  // possible: it fits with room to spare, it fits but leaves the medium nearly
  // full, or it only fits by eating the reserve the system keeps for its own files.
  // The last one needs an explicit go-ahead, because a full medium costs the device
  // its config and its OTA room.
  const ensureFreeSpace = (file: File) => {
    // A resumed upload already holds part of the medium, so the bytes still to be
    // sent are unknown on this side. The device checks the remainder itself.
    if (incompleteFileName) {
      startUpload(file, false);
      return;
    }

    const spaceMethod = media === "sd" ? "getSDStorageSpace" : "getStorageSpace";
    send(spaceMethod, {}, resp => {
      if ("error" in resp) {
        // Without a free space reading, let the device decide.
        startUpload(file, false);
        return;
      }

      const { bytesFree, bytesAvail } = resp.result as {
        bytesFree: number;
        bytesAvail?: number;
      };
      // An older device reports no bytesAvail; the reserve is then the only limit
      // it is willing to relax, so treat the free figure as the absolute ceiling.
      const absoluteFree = typeof bytesAvail === "number" ? bytesAvail : bytesFree;

      if (file.size > absoluteFree) {
        setUploadError(
          $at("Not enough free space: the file needs {{size}}, {{free}} available")
            .replace("{{size}}", formatters.bytes(file.size))
            .replace("{{free}}", formatters.bytes(absoluteFree)),
        );
        setUploadState("idle");
        return;
      }

      if (file.size > bytesFree) {
        setUploadState("idle");
        setSpaceConfirm({ file, bytesFree, bytesAvail: absoluteFree });
        return;
      }

      if (file.size > bytesFree * 0.8) {
        setSpaceNotice(
          $at("This upload will leave only {{free}} on the device")
            .replace("{{free}}", formatters.bytes(bytesFree - file.size)),
        );
      }

      startUpload(file, false);
    });
  };

  async function handleHttpUpload(
    file: File,
    alreadyUploadedBytes: number,
    dataChannel: string,
  ) {
    const uploadUrl = `${DEVICE_API}/storage/upload?uploadId=${dataChannel}`;

    const xhr = new XMLHttpRequest();
    xhrRef.current = xhr;
    xhr.open("POST", uploadUrl, true);
    xhr.setRequestHeader('Content-Range', `bytes ${alreadyUploadedBytes}-${file.size-1}/${file.size}`);

    let lastUploadedBytes = alreadyUploadedBytes;
    let lastUpdateTime = Date.now();
    const speedHistory: number[] = [];

    xhr.upload.onprogress = event => {
      if (event.lengthComputable) {
        const totalUploaded = alreadyUploadedBytes + event.loaded;
        const totalSize = file.size;

        const now = Date.now();
        const timeDiff = (now - lastUpdateTime) / 1000; // in seconds
        const bytesDiff = totalUploaded - lastUploadedBytes;

        if (timeDiff > 0) {
          const instantSpeed = bytesDiff / timeDiff; // bytes per second

          // Add to speed history, keeping last 5 readings
          speedHistory.push(instantSpeed);
          if (speedHistory.length > 5) {
            speedHistory.shift();
          }

          // Calculate average speed
          const averageSpeed =
            speedHistory.reduce((a, b) => a + b, 0) / speedHistory.length;

          setUploadSpeed(averageSpeed);
          setUploadProgress((totalUploaded / totalSize) * 100);
        }

        lastUploadedBytes = totalUploaded;
        lastUpdateTime = now;
      }
    };

    xhr.onload = () => {
      if (xhr.status === 200) {
        setUploadState("success");
        setTimeout(() => {
           onBack()
        }, 1000)
      } else {
        const message = parseUploadErrorMessage(xhr, xhr.statusText);
        console.error("Upload error:", xhr.status, message);
        setUploadError(message);
        setUploadState("idle");
      }
    };

    xhr.onerror = () => {
      // A reset in the middle of the body means the device dropped the request:
      // it refuses an upload that does not fit on the medium it writes to.
      console.error("XHR error:", xhr.statusText);
      setUploadError(
        $at("Upload connection lost. Check the free space on the device and retry."),
      );
      setUploadState("idle");
    };
    
    xhr.onabort = () => {
        console.log("Upload aborted");
        setUploadState("idle");
    }

    // Prepare the data to send
    const blob = file.slice(alreadyUploadedBytes);

    // Send the file data
    xhr.send(blob);
  }

  const handleCancelUpload = () => {
    if (xhrRef.current) {
      xhrRef.current.abort();
      xhrRef.current = null;
    }
    if (rtcDataChannelRef.current) {
      rtcDataChannelRef.current.close();
      rtcDataChannelRef.current = null;
    }
    setUploadState("idle");
    setUploadProgress(0);
    setUploadSpeed(null);
    setUploadedFileName(null);
    setUploadedFileSize(null);
    setSpaceNotice(null);
    onBack();
  };

  const handleFileChange = (event: React.ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    if (file) {
      // Reset the upload error when a new file is selected
      setUploadError(null);
      setSpaceConfirm(null);
      setSpaceNotice(null);

      if (
        incompleteFileName &&
        file.name !== incompleteFileName.replace(".incomplete", "")
      ) {
        setFileError(
          $at("Please select the file {{fileName}} to continue the upload.").replace("{{fileName}}", incompleteFileName.replace(".incomplete", "")),
        );
        // Clear the input value to allow selecting the same file again if needed
        event.target.value = "";
        return;
      }

      setFileError(null);
      const validationError = validateSelectedFile(file);
      if (validationError) {
        setFileError(validationError);
        setUploadState("idle");
        event.target.value = "";
        return;
      }
      console.log(`File selected: ${file.name}, size: ${file.size} bytes`);
      setUploadedFileName(file.name);
      setUploadedFileSize(file.size);

      ensureFreeSpace(file);
    }
    // Clear the input value to allow selecting the same file again if needed
    event.target.value = "";
  };

  return (
    <div className="w-full space-y-4 my-4">
        <div
          className="animate-fadeIn space-y-2 opacity-0"
          style={{
            animationDuration: "0.7s",
          }}
        >
          <div
            onClick={() => {
              if (uploadState === "idle") {
                fileInputRef.current?.click();
              }
            }}
            className="block select-none"
          >
            <div className="group">
              <Card
                className={cx("transition-all duration-300", {
                  "cursor-pointer hover:bg-blue-50/50 dark:hover:bg-blue-900/50":
                    uploadState === "idle",
                })}
              >
                <div className="w-full px-4 py-6">
                  <div className="flex flex-col items-center justify-center text-center">
                    {uploadState === "idle" && (
                      <div className="space-y-1">
                        <div className="inline-block">

                            <div className="p-1">
                              <UploadSvg className={`h-[24px] w-[24px] shrink-0 ${text_primary_color}`} />
                            </div>

                        </div>
                        <div style={{fontSize: "14px",fontWeight: "400"}} className=" text-[rgba(22,152,217,1)] dark:text-white">
                          {incompleteFileName 
                            ? (
                                <div className="flex flex-col items-center gap-1">
                                  <span className="font-semibold">{$at("Resume Upload")}</span>
                                  <span>{$at("Click here to select {{fileName}} to resume upload").replace("{{fileName}}", formatters.truncateMiddle(incompleteFileName.replace(".incomplete", ""), 30))}</span>
                                </div>
                              )
                            : $at("Click here to upload")
                          }
                        </div>
                        {/*<p className="text-xs leading-none text-slate-700 dark:text-slate-300">*/}
                        {/*  {$at("Do not support directories")}*/}
                        {/*</p>*/}
                      </div>
                    )}

                    {uploadState === "uploading" && (
                      <div className="w-full max-w-sm space-y-2 text-left">
                        <div className="inline-block">
                          <Card>
                            <div className="p-1">
                              <LuUpload className="h-4 w-4 shrink-0 text-[rgba(22,152,217,1)] dark:text-[rgba(45,106,229,1)]" />
                            </div>
                          </Card>
                        </div>
                        <h3 className="leading-non text-lg font-semibold text-black dark:text-white">
                          {$at("Uploading")} {formatters.truncateMiddle(uploadedFileName, 30)}
                        </h3>
                        <p className="text-xs leading-none text-slate-700 dark:text-slate-300">
                          {formatters.bytes(uploadedFileSize || 0)}
                        </p>
                        <div className="w-full space-y-2">
                          <div className="h-3.5 w-full overflow-hidden rounded-full bg-slate-300 dark:bg-slate-700">
                            <div
                              className="h-3.5 rounded-full bg-[rgba(22,152,217,1)] transition-all duration-500 ease-linear dark:bg-[rgba(45,106,229,1)]"
                              style={{ width: `${uploadProgress}%` }}
                            ></div>
                          </div>
                          <div className="flex justify-between text-xs text-slate-600 dark:text-[#ffffff]">
                            <span>{$at("Uploading...")}...</span>
                            <span>
                              {uploadSpeed !== null
                                ? `${formatters.bytes(uploadSpeed)}/s`
                                : $at("Calculating...")}
                            </span>
                          </div>
                        </div>
                        <AntdButton
                          danger
                          size="small"
                          icon={<LuX />}
                          onClick={(e) => {
                            e.stopPropagation();
                            handleCancelUpload();
                          }}
                        >
                          {$at("Cancel")}
                        </AntdButton>
                      </div>
                    )}

                    {uploadState === "success" && (
                      <div className="space-y-2">
                        <div className="inline-block">
                          <Card>
                            <div className="p-1">
                              <LuCheck className="h-4 w-4 shrink-0 text-blue-500 dark:text-blue-400" />
                            </div>
                          </Card>
                        </div>
                        <h3 className="text-sm leading-none font-semibold text-black dark:text-white">
                          {$at("Upload Successful")}
                        </h3>
                        <p className="text-xs leading-none text-slate-700 dark:text-slate-300">
                          {formatters.truncateMiddle(uploadedFileName, 40)} {$at("Uploaded")}
                        </p>
                        <AntdButton
                          type="primary"
                          size="small"
                          onClick={() => {
                            setUploadState("idle");
                            setUploadedFileName(null);
                            setUploadedFileSize(null);
                            setUploadProgress(0);
                            setUploadSpeed(null);
                          }}
                        >
                          {$at("Confirm")}
                        </AntdButton>
                      </div>
                    )}
                  </div>
                </div>
              </Card>
            </div>
          </div>
          <input
            type="file"
            onChange={handleFileChange}
            className="hidden"
            ref={fileInputRef}
            accept={accept}
          />
          {fileError && (
            <p className="mt-2 text-sm text-red-600 dark:text-red-400">{fileError}</p>
          )}
          {spaceNotice && (
            <div
              className="mt-2 animate-fadeIn rounded-md border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-700 dark:bg-amber-950 dark:text-amber-200"
              style={{ animationDuration: "0.7s" }}
            >
              {$at(
                "{{message}}. The device may not have room left for its own files.",
              ).replace("{{message}}", spaceNotice)}
            </div>
          )}
          {spaceConfirm && (
            <div
              className="mt-2 animate-fadeIn space-y-2 rounded-md border border-red-300 bg-red-50 px-3 py-2 dark:border-red-800 dark:bg-red-950"
              style={{ animationDuration: "0.7s" }}
            >
              <p className="text-sm text-red-700 dark:text-red-300">
                {$at(
                  "Not enough free space without using the {{reserve}} the system keeps: the file needs {{size}}, {{free}} available. Uploading anyway may leave the device without room for its own files.",
                )
                  .replace("{{reserve}}", formatters.bytes(spaceConfirm.bytesAvail - spaceConfirm.bytesFree))
                  .replace("{{size}}", formatters.bytes(spaceConfirm.file.size))
                  .replace("{{free}}", formatters.bytes(spaceConfirm.bytesFree))}
              </p>
              <div className="flex gap-2">
                <AntdButton
                  danger
                  size="small"
                  onClick={() => startUpload(spaceConfirm.file, true)}
                >
                  {$at("Upload anyway")}
                </AntdButton>
                <AntdButton size="small" onClick={() => setSpaceConfirm(null)}>
                  {$at("Cancel")}
                </AntdButton>
              </div>
            </div>
          )}
        </div>

        {/* Display upload error if present */}
        {uploadError && (
          <div
            className="mt-2 animate-fadeIn truncate text-sm text-red-600 dark:text-red-400 opacity-0"
            style={{ animationDuration: "0.7s" }}
          >
            Error: {uploadError}
          </div>
        )}

        <div
          className="flex w-full animate-fadeIn items-end opacity-0"
          style={{
            animationDuration: "0.7s",
            animationDelay: "0.1s",
          }}
        >
        </div>
      {isMobile&&<div className="h-[30px]"></div>}
    </div>
  );
}
