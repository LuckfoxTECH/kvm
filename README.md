![luckfox](https://github.com/LuckfoxTECH/luckfox-pico/assets/144299491/cec5c4a5-22b9-4a9a-abb1-704b11651e88)
[中文](./README_CN.md)
# Luckfox PicoKVM
Luckfox PicoKVM is a lightweight IP KVM operation and maintenance tool. It allows remote access to a target device’s display and simulates HID input over the network, enabling contactless operation and management of development boards, PCs, and servers. The product delivers stable, low-latency video capture and remote control, making it well-suited for scenarios such as remote computer management and server maintenance. The software is based on a secondary development of [JetKVM](https://jetkvm.com/).

## Features
* **Micro SD card support**: Used for software boot settings or storage expansion
* **USB multifunction configuration**: Supports emulating a USB sound card or MTP device. Files in the shared MTP directory can be uploaded or downloaded via HTTP
* **Serial port control**: Connects to the serial port of the controlled device for control and debugging
* **IO level configuration**: Controls expansion IO output (high/low level)
* **1.54-inch touchscreen**: Displays IP address, connection status, and system runtime status
* **Multiple remote access methods**: Remote management via WebRTC through cross-network connections or FRP reverse proxy

## Compilation
* Compile frontend only
  ```bash
  make frontend
  ```
* Compile backend only
  ```bash
  make build_dev
  ```
* Full compilation
  ```bash
  make build_release
  ```
* Compile to generate **bin/kvm_app**, then upload the file to Luckfox PicoKVM via SSH or MTP, replacing **/userdata/picokvm/bin/kvm_app**

## Detailed Usage Instructions
[Luckfox PicoKVM](https://wiki.luckfox.com/Luckfox-PicoKVM/)

### Optional WebRTC UDP ports

By default, WebRTC chooses UDP ports dynamically. On networks that require
explicit firewall rules, open **Settings → Advanced**, enable **Developer Mode**,
then open **Edit Configuration** and add these top-level fields to the existing
configuration:

```json
{
  "webrtc_udp_port_min": 50000,
  "webrtc_udp_port_max": 50000
}
```

Set both fields to the same port for a shared UDP listener, or specify an
inclusive range with different endpoints. Both values must be integers from
1 to 65535, with the minimum no greater than the maximum. Omit both fields
or set both to `0` for dynamic ports. Restart the application to apply changes.

This controls direct UDP ICE host candidates. It does not change the HTTP(S)
port, firewall rules, the port assigned by a TURN relay, or the port seen
through NAT. The single-port mode does not constrain separate STUN sockets.
If the fixed listener cannot bind, the application reports the error rather
than silently using a different port. Ensure the port is available before
enabling this mode.
