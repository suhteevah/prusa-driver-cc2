# prusa-driver-cc2

A [Prusa Connect Local](https://github.com/prusa3d/prusa-connect) printer driver for the **Elegoo Centauri Carbon 2** (CC2), with or without its CANVAS four-spool feeder. With it, a CC2 shows up in Connect Local next to your Prusa printers: live state and temperatures, CANVAS trays as tool slots, files on the printer, uploads, print start/pause/stop, camera, and material use per tray.

This repository is everything needed to run it: the driver, a step-by-step guide, the patches that wire it into Prusa Connect Local, and example deployment files.

**Start here: [docs/GUIDE.md](docs/GUIDE.md)** (from zero to a CC2 in Connect Local).

> Not affiliated with, endorsed by, or supported by Prusa Research or Elegoo. "Prusa", "Prusa Connect", "Elegoo", "Centauri Carbon" and "CANVAS" are their owners' trademarks, used here only to say what this works with.

## Status

Experimental. Built and run by one person on two CC2s (firmware 02.01.01.13 and 02.01.00.00) since late November 2026. "Verified" below means seen working on a real printer; "untested" means it exists and passes the tests against a fake printer, but nobody has watched it work on hardware yet.

| Area | State |
| --- | --- |
| Connect, identity (serial, firmware), live telemetry (state, temps, fans, speed, position, progress) | Verified |
| CANVAS trays as slots `0.0`-`0.3` (material, colour, active tray) | Verified |
| Light on/off | Verified |
| Files on the printer: list, thumbnail preview, delete | Verified |
| Upload from Connect to the printer (a 146 MB file took ~21 s over Wi-Fi) | Verified |
| Finished prints close as FINISHED (job latch) | Unit-tested against a replayed capture of a real print end; live confirmation pending |
| Per-tray filament odometer, so the materials module debits the right spool | Verified (spools drop during a print) |
| Start print with `slot_map` (each filament to the nearest-colour tray of the same material) | Verified (multi-colour prints come out in the right colours) |
| Refuse a start when a colour is not loaded (`COLOUR_NOT_LOADED`, `colour_max_de`) | Verified (it refused jobs whose colours were not in the trays) |
| Refuse a file sliced for another printer (`WRONG_PRINTER`) | Untested on hardware |
| Pause, resume, stop from Connect | Untested on hardware |
| Set nozzle/bed temperature, speed, home | Untested on hardware |
| Event log to the Prusa printer logs module (syslog) | Deployed, not confirmed on the logs page |
| Camera (the CC2's MJPEG stream as a Connect camera; Connect feature, no driver code) | Verified |
| CANVAS load / unload / edit tray from Connect | **Not implemented** |
| Nozzle diameter, high-flow, hardened in the Tools table | **Not possible**: the CC2 does not report them |
| Thumbnails for files sliced by ElegooSlicer's headless CLI | **Not possible** from the driver: the CLI writes no thumbnail block |
| Connect's own `tool_mapping` argument on print start | **Not read**; the driver builds its own map |
| Out-of-process driver (no patching Prusa Connect) | **Not possible yet**: upstream has not shipped it |

Known gaps in more detail: [docs/2026-12-02-cc2-gaps.md](docs/2026-12-02-cc2-gaps.md) and the Troubleshooting section of the guide. Changes: [CHANGELOG.md](CHANGELOG.md).

## Quick start (if you know Prusa Connect Local already)

1. Put the CC2 in **LAN Only Mode** and note its access code.
2. Clone `prusa3d/prusa-connect`, then `deploy/build-image.sh <checkout> <tag>`: it copies this driver into `third_party/`, applies `deploy/patches/0001-core-elegoo-cc2-driver.patch`, and builds the image with `EXTRA_BUILD_TAGS="observability postgres"`.
3. Run it with [deploy/prusa-connect.container](deploy/prusa-connect.container) (podman quadlet) or [deploy/docker-compose.yml](deploy/docker-compose.yml), using [deploy/config.yaml](deploy/config.yaml) (it lists **both** `xbuddy` and `cc2` connectors).
4. First-run wizard: turn the self-upgrade **off** (a stock upgrade drops the driver).
5. Add the printer: `PUT /api/v1/connector-endpoints/<name>` with `If-None-Match: *` and `{"connector":"cc2","address":"<PRINTER_IP>","enabled":true,"options":{"access_code":"<ACCESS_CODE>"}}`.

Every step, with the why and the gotchas: [docs/GUIDE.md](docs/GUIDE.md).

## How the CC2 talks

The CC2 does not speak SDCP like the first Centauri Carbon. It runs an MQTT broker on port 1883 (user `elegoo`, password = the access code) and exchanges JSON requests on topics built from its serial number. Files go over `PUT http://<printer>:80/upload` in 1 MiB ranged chunks. Discovery is a UDP probe to port 52700. The printer answers local clients **only in LAN-only mode**; in cloud mode the driver refuses with `CLOUD_MODE`.

Protocol sources (community measurements, plus Elegoo's own SDK):
- `docs/protocol-elegoo-cc2.md` in [Lore09/ha-generic-3dprinter-controller](https://github.com/Lore09/ha-generic-3dprinter-controller)
- [danielcherubini/elegoo-homeassistant](https://github.com/danielcherubini/elegoo-homeassistant) (`cc2/`)
- [ELEGOO-3D/elegoo-link](https://github.com/ELEGOO-3D/elegoo-link)

## What the driver maps

| Area | Details |
| --- | --- |
| Identity | method 1001: serial, firmware (`software_version.ota_version`) |
| Telemetry | method 1002 full status plus 6000 deltas, deep-merged. Full re-read every 5 min, or when a delta is dropped |
| State words | IDLE, BUSY, PRINTING, PAUSED, FINISHED, STOPPED, ERROR, from `machine_status.status` / `sub_status` |
| Paths | `/state`, `/tools/0/nozzle_temp` + target, `/temperature/bed` + target, `/temperature/chamber`, `/speed`, `/axis/{x,y,z}`, `/fans/*` (%), `/chamber/led_intensity`, `/job/{id,path,name,state,progress,time_printing,time_remaining,outcome}` (latched until the next print so Connect can close the job with its outcome), `/build_volume/*` = 256, `/network/wifi_mac`, `/network/wifi_ipv4` |
| CANVAS | method 2005, read on connect, every 60 s, and when a delta mentions it. `/tools/0/feeder` (CANVAS, MMU, 4 slots) plus slots `0.0`-`0.3` with active flag, material and colour, and `odometer_e` / `odometer_id` per slot (extruder position integrated against the feeding tray; the CC2 has no per-slot counter) |
| Commands | pause 1021, stop 1022, resume 1023, start print 1020 (`printer_check: true`, `slot_map`), nozzle/bed temperature 1028, speed 1031 (nearest of 50/100/150/200 %), home 1026, light 1029 |
| Files | internal storage `local` (free space from 1048), listing 1044, file facts 1046 + thumbnail 1045 (base64 PNG, 144x144), delete 1047. No folders |
| Upload | MD5 over the whole file, 1 MiB ranged PUTs on one kept-alive connection, no retries |
| Discovery | UDP `{"id":0,"method":7000}` to port 52700 when no `serial` option is set; refuses cloud mode up front |
| Logging | `slog` at debug: every request, answer, delta, patch batch, chunk, and connection event |

Endpoint options: `access_code` (default `123456`), `serial` (default: discovered), `http_port` (default `80`), `colour_max_de` (default `30`, `off` disables), `syslog` (default `127.0.0.1:13514`, `off` disables), `mac` (default: derived from the serial). Connector `config`: `timeout` (default `10s`).

## Building and testing the driver alone

The Prusa Connect SDK is not published as a Go module yet, so `go.mod` points at a checkout beside this one:

```sh
git clone https://github.com/prusa3d/prusa-connect
git clone https://github.com/suhteevah/prusa-driver-cc2
cd prusa-driver-cc2
go build ./...
go test ./...                           # Prusa's driver conformance suite + a fake CC2 (MQTT broker + recorded answers)
CC2_TEST_LOG=1 go test -v -run State    # with the driver's debug log
```

## Related

- [suhteevah/pcl-instructions](https://github.com/suhteevah/pcl-instructions): an instructions viewer module for Prusa Connect Local.
- [OpenPrintTag database PR #382](https://github.com/OpenPrintTag/openprinttag-database/pull/382): adds the Elegoo filament line-up to the catalogue the materials module imports.
- Upstream issues for doing this without patches: prusa3d/prusa-connect#133 (Docker builds with composed drivers) and #134 (out-of-process drivers).

## Licence

- The driver (everything in this repository except what is listed next) is **MIT**, see [LICENSE](LICENSE).
- **Prusa Connect / Prusa Connect Local is not ours.** It is (c) Prusa Research a.s. under OCL v1.1 + Micro v1 + NoSaaS v1 + SWAtt v1. `deploy/config.yaml` is their sample configuration with marked edits, and the files in `deploy/patches/` are changes to their code; both stay under their licence, not MIT. Read their LICENSE before running a modified server for anyone else (the NoSaaS add-on in particular).
