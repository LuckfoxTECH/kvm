// uploadStartErrorMessage turns the device's refusal of an upload start into a
// sentence. The device reports an unavailable medium as one message carrying a
// reason token, and a stale partial upload with a byte count, so both shapes are
// spelled out here instead of putting a token or a bare Go error on the screen.

type Translate = (text: string) => string;

export function uploadStartErrorMessage(
  error: { message?: string; data?: string },
  $at: Translate,
): string {
  const message = error.data || error.message || "";

  const sdReason = /^sd card is not available: (\S+)$/.exec(message)?.[1];
  if (sdReason) {
    switch (sdReason) {
      case "boot_device":
        return $at("The SD card slot is unavailable: the system boots from this card");
      case "no_partition":
        return $at("The SD card has no partition, format it before uploading");
      case "mount_failed":
        return $at("Failed to mount the SD card, check that it is inserted");
      default:
        return $at("The SD card is not available");
    }
  }

  const stale = /^stale partial upload of "(.+)" holds (.+), delete .+$/.exec(message);
  if (stale) {
    return $at(
      "A previous upload of {{file}} left {{size}} on the device, delete the .incomplete file and retry",
    )
      .replace("{{file}}", stale[1])
      .replace("{{size}}", stale[2]);
  }

  return message;
}
