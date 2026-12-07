# Elegoo Centauri Carbon 2 in Prusa Connect Local: the full guide

From nothing to a CC2 (with or without CANVAS) showing up, printing and debiting spools in a self-hosted Prusa Connect Local server.

Placeholders used throughout. Replace them with your own values, and never paste your real access code into an issue or a forum post:

| Placeholder | Meaning |
| --- | --- |
| `<PRINTER_IP>` | the CC2's address on your LAN, e.g. `192.0.2.10` |
| `<ACCESS_CODE>` | the CC2's access code (printer screen, see step 2) |
| `<SERIAL>` | the CC2's serial number (optional, discovered automatically) |
| `<SERVER_IP>` | the machine running Prusa Connect Local |
| `connect.example.lan` | the name you reach Connect Local by (or just `<SERVER_IP>:8080`) |
| `<TAG>` | the image tag you build, e.g. `0.1.0-cc2.1` |
| `<TOKEN>` | a Connect Local API token (step 9) |
| `<DEVICE_ID>` | the UUID Connect gives the printer once it is added |

Contents

1. [How it fits together](#1-how-it-fits-together)
2. [Requirements](#2-requirements)
3. [Prepare the printer: LAN-only mode, access code, serial](#3-prepare-the-printer)
4. [Get the Prusa Connect Local source](#4-get-the-prusa-connect-local-source)
5. [Add the driver to the source](#5-add-the-driver-to-the-source)
6. [Build the image](#6-build-the-image)
7. [config.yaml](#7-configyaml)
8. [Run it: systemd quadlet or compose](#8-run-it)
9. [First-run wizard](#9-first-run-wizard)
10. [Add the printer](#10-add-the-printer)
11. [Camera](#11-camera)
12. [Slicing and sending files](#12-slicing-and-sending-files)
13. [Colours, filament metadata and the colour check](#13-colours-filament-metadata-and-the-colour-check)
14. [Multi-colour: the CANVAS slot map](#14-multi-colour-the-canvas-slot-map)
15. [Optional: materials, printer logs, metrics, reverse proxy](#15-optional-extras)
16. [Troubleshooting](#16-troubleshooting)
17. [Updating](#17-updating)
18. [Known gaps](#18-known-gaps)

---

## 1. How it fits together

```
 Connect Local server (container)                         Elegoo CC2 (LAN-only mode)
 +---------------------------------+                      +--------------------------+
 | web app + API      :8080        |   MQTT  tcp/1883 --> | MQTT broker (user elegoo,|
 | connector "xbuddy" (Prusa)      |                      |   password = access code)|
 | connector "cc2" (this driver) --+-- HTTP  tcp/80   --> | upload (PUT /upload)     |
 | metrics            :9464        |   UDP   52700    --> | discovery                |
 +---------------------------------+                      | camera MJPEG tcp/8080    |
           ^  browser / slicer / API                      +--------------------------+
```

- The driver lives **inside** the server binary. Prusa Connect Local cannot load drivers from outside yet (upstream issues prusa3d/prusa-connect#133 and #134), so you build your own image from Prusa's source with this driver added. That is what steps 4 to 6 do.
- The server **dials the printer**, not the other way round. The CC2 needs no setting pointing at the server; the server only needs to reach the printer's ports 1883, 80 (and 8080 for the camera).
- Prusa printers (xBuddy) keep working in the same server, as long as `config.yaml` lists both connectors (step 7).

## 2. Requirements

- A Linux machine that stays on (amd64 tested; others untested), on the same LAN as the printer.
- **podman 4.4 or newer** (for systemd quadlets) **or** Docker with Compose v2.
- `git`, `bash`, `tar`.
- Enough memory to build: the image build runs a Node stage and a Go stage. On a small or busy box it can take a long time; run it detached (see step 6). 4 GB free RAM is a comfortable minimum (estimate, not measured).
- Go (the version in `go.mod`) only if you want to run the driver's own tests. The image build brings its own Go.
- An Elegoo Centauri Carbon 2. The driver was run on firmware **02.01.01.13** and **02.01.00.00**. The shipped capability profile claims only 02.01.01.13; update the printer if you can.

## 3. Prepare the printer

### 3.1 LAN-only mode (required)

On the printer: **Settings -> Network -> LAN Only Mode -> on**. In cloud mode the printer's broker accepts a local client and then never answers, and the driver refuses with `CLOUD_MODE`. The screen can sit on "switching" for a long time; give it a few minutes, or power-cycle it. Note that LAN-only mode disconnects the Elegoo cloud app.

### 3.2 Access code

The access code is on the printer's network settings screen. It is the MQTT password and the upload token. Read it carefully: capital `I` and lower-case `l` look alike on that screen, and a wrong code gives `ACCESS_CODE_REFUSED`.

### 3.3 A fixed address

The CC2 is Wi-Fi only. Give it a DHCP reservation in your router so `<PRINTER_IP>` never changes; the endpoint stores an address, not a name.

### 3.4 Serial (optional)

You do not have to enter the serial: when the endpoint has no `serial` option, the driver asks the printer over UDP. You can do the same by hand to check the printer is in LAN mode and reachable:

```sh
# unicast works; a broadcast probe gets no answer from the CC2
printf '{"id":0,"method":7000}' | nc -u -w 2 <PRINTER_IP> 52700
```

The answer carries `sn` (the serial), the firmware, and the LAN status. If nothing comes back, check the address and that LAN-only mode is on.

Check the ports from the server machine too:

```sh
nc -vz <PRINTER_IP> 1883   # MQTT
nc -vz <PRINTER_IP> 80     # uploads
nc -vz <PRINTER_IP> 8080   # camera
```

## 4. Get the Prusa Connect Local source

```sh
git clone https://github.com/prusa3d/prusa-connect
git clone https://github.com/suhteevah/prusa-driver-cc2
```

The patches in `deploy/patches/` were made against prusa-connect commit `11abce39` (main on 2026-12-07). If they do not apply to a newer main, check that commit out first:

```sh
cd prusa-connect && git checkout 11abce39 && cd ..
```

(The author's own server runs the same driver and patches on a slightly older main, `a4af5a57`. An image built from `11abce39` with these patches has been compiled and unit-tested, but not yet run as a server.)

## 5. Add the driver to the source

`deploy/build-image.sh` does all of this for you (step 6). By hand, it is three things.

### 5.1 Copy the driver into `third_party/`

```sh
mkdir -p prusa-connect/third_party/prusa-driver-cc2
( cd prusa-driver-cc2 && tar --exclude=.git --exclude=./deploy --exclude=./docs -cf - . ) \
  | ( cd prusa-connect/third_party/prusa-driver-cc2 && tar -xf - )
```

### 5.2 Apply the core patch

```sh
cd prusa-connect
git apply ../prusa-driver-cc2/deploy/patches/0001-core-elegoo-cc2-driver.patch
```

What `0001-core-elegoo-cc2-driver.patch` changes, so you can redo it by hand if it stops applying:

1. **`internal/app/builtin/elegoocc2.go`** (new file), the blank import whose `init` registers the driver:

   ```go
   package builtin

   // The Elegoo Centauri Carbon 2 driver, carried in third_party/ on the local
   // cc2-driver branch until out-of-process drivers ship. Its init registers it.
   import _ "github.com/suhteevah/prusa-driver-cc2"
   ```

2. **`go.mod`**: require the driver and point it at the copy in `third_party/` (plus paho.mqtt 1.5.1 -> 1.5.2, which the driver needs; `go.sum` follows):

   ```
   require github.com/suhteevah/prusa-driver-cc2 v0.0.0   // in the indirect block is fine

   replace github.com/suhteevah/prusa-driver-cc2 => ./third_party/prusa-driver-cc2
   ```

3. **`docker/server/Dockerfile`**: copy the driver's `go.mod`/`go.sum` before `go mod download`, right after the line `COPY sdk/go.mod ./sdk/`:

   ```dockerfile
   COPY third_party/prusa-driver-cc2/go.mod third_party/prusa-driver-cc2/go.sum ./third_party/prusa-driver-cc2/
   ```

4. **`internal/app/connectors.go`**: let a driver outside the core hand over its capability profile as a profile file (`ProfileJSON() []byte`). Without this the server mounts the CC2 with no capability profile, and the commands it can take are not declared. Plus `internal/app/builtin/elegoocc2_profile_test.go`, which checks the driver's profile file validates.

### 5.3 Optional patches

| Patch | What it does | Needed? |
| --- | --- | --- |
| `0002-ui-camera-autoplay.patch` | Camera views play their live stream as soon as they are shown (camera panel, printer status panel, dashboard tile, printers grid) instead of waiting for a click. | No; quality of life. |
| `0003-materials-0.3.0-diameter-fix-and-tag-reader.patch` | Materials module 0.3.0: fixes `diameter_um = 1` for catalogue packages (OpenPrintTag moved `filament_diameter` to millimetres), and adds the NFC tag-reader routes (`POST /tags/read`, `POST /spools/{id}/tag`). Includes two database migrations. | Only if you use the materials module and see 1 um diameters. Check upstream first; it may have fixed this by the time you read it. |

Apply them the same way (`git apply ...`), or pass them to `build-image.sh` as extra arguments.

## 6. Build the image

```sh
cd prusa-driver-cc2
deploy/build-image.sh ../prusa-connect <TAG>                 # podman
ENGINE=docker deploy/build-image.sh ../prusa-connect <TAG>   # docker
# with optional patches:
deploy/build-image.sh ../prusa-connect <TAG> deploy/patches/0002-ui-camera-autoplay.patch
```

That makes `localhost/prusa-connect-cc2:<TAG>`. The plain command it runs, from the prusa-connect checkout:

```sh
podman build -f docker/server/Dockerfile \
  --build-arg EXTRA_BUILD_TAGS="observability postgres" \
  -t localhost/prusa-connect-cc2:<TAG> .
```

**Do not drop the build tags.** Which optional parts the binary contains is decided at build time from the repository's `config/config.yaml`, not from your wizard answers. If the wizard later turns metrics on and the binary was built without `observability`, the server refuses to start. `postgres` keeps the Postgres store available; it costs nothing if you use SQLite.

On a slow or memory-starved machine, run the build detached so a dropped SSH session does not kill it:

```sh
nohup nice -n 15 deploy/build-image.sh ../prusa-connect <TAG> > build.log 2>&1 &
```

Alternative without Docker (untested): upstream has `make compose-build BUILD_FILE=../prusa-driver-cc2/build.yaml`, which composes the driver into a plain binary without touching the core tree. It does not carry the profile-file change from 5.2 item 4, so capabilities may be missing.

## 7. config.yaml

Use [`deploy/config.yaml`](../deploy/config.yaml). It is upstream's own `config/config.yaml` with these edits, each marked `# cc2:`:

1. **Connectors (the important one).**

   ```yaml
   core:
     connectors:
       xbuddy:
         type: xbuddy
         enabled: true
       cc2:
         type: elegoo-cc2
         enabled: true
         config:
           timeout: 10s
   ```

   **Gotcha:** leaving `connectors` out mounts xBuddy with defaults, but naming **any** connector mounts **only** the named ones. If you list only `cc2`, every Prusa printer disappears. The name `cc2` is what the printer endpoint refers to in step 10 (`"connector":"cc2"`). Connectors are mounted at start, so changes need a restart.

2. `log.level: debug`. The driver logs every MQTT request, answer and delta at debug, which is what you want while setting up. Drop it to `info` once things work if the log is too chatty.

3. `trusted_proxies: [127.0.0.1, 10.88.0.0/16]`. Only if a reverse proxy sits in front (see 15.4). `10.88.0.0/16` is podman's default bridge network; Docker's default is `172.17.0.0/16`. Without a proxy, leave upstream's `[]`.

4. A commented-out `allowed_extensions` for the `local` storage, for people who also keep PDFs there. Not needed for G-code.

Also worth knowing: `max_upload_size` (default 200 MiB). Multi-colour CC2 files get big (one 4-colour plate here was 146 MB). Raise it if uploads of large files are refused.

## 8. Run it

Ports the server uses:

| Port | What | Needed |
| --- | --- | --- |
| 8080/tcp | web app and API | yes |
| 9464/tcp | Prometheus metrics | only if you turn metrics on |
| 13514/udp, 8514/udp | Prusa printer logs module (Buddy-firmware printers) | optional; the CC2 driver sends from inside the container |

### 8.1 podman + systemd quadlet

```sh
sudo mkdir -p /opt/prusa-connect
sudo cp deploy/config.yaml /opt/prusa-connect/config.yaml
sed 's/<TAG>/0.1.0-cc2.1/' deploy/prusa-connect.container | sudo tee /etc/containers/systemd/prusa-connect.container
sudo systemctl daemon-reload
sudo systemctl start prusa-connect
journalctl -u prusa-connect -f
```

See [`deploy/prusa-connect.container`](../deploy/prusa-connect.container). The quadlet runs the container read-only with all capabilities dropped, mounts `config.yaml` read-only, and keeps four named volumes: `prusa-connect-config` (holds the wizard's answers in `config.d/setup.yaml`; keep it), `-data` (database), `-files`, `-storage`. The first start runs migrations, hence `TimeoutStartSec=600`.

The image must exist for the user systemd runs the quadlet as (root, above). Build as that user, or `podman save | sudo podman load`.

### 8.2 Docker Compose

```sh
cp deploy/docker-compose.yml deploy/config.yaml /srv/prusa-connect/
cd /srv/prusa-connect
PCL_CC2_TAG=<TAG> docker compose up -d
docker compose logs -f
```

### 8.3 Check it is up

```sh
curl -s http://<SERVER_IP>:8080/api/v1/health
```

The log should show the `cc2` connector mounted next to `xbuddy`. If the container restarts in a loop, see Troubleshooting.

## 9. First-run wizard

Open `http://<SERVER_IP>:8080` (or `http://connect.example.lan`). The wizard asks for:

- **The admin account.** Pick your own user name and a strong password.
- **The printer address**: the URL your *Prusa* printers use to reach this server, e.g. `http://connect.example.lan:80` behind a proxy, or `http://<SERVER_IP>:8080`. The CC2 does not use it (the server dials the CC2).
- **Metrics address**: if you want metrics, type **`:9464`**, with the colon. A bare `9464` is rejected.
- **Upgrades: turn the self-upgrade OFF** (`upgrade.enabled: false`). The upgrader replaces the binary with a stock Prusa release, and a stock release has no CC2 driver: your CC2 vanishes on the next upgrade. You update by rebuilding (step 17).

The answers are saved as `config.d/setup.yaml` in the config volume. To redo one, edit that file in the volume and restart.

API token: create one in the web app for your admin user (account / API tokens; the exact menu name may differ between versions). It needs permission to manage printers. Use it as `<TOKEN>` below.

## 10. Add the printer

```sh
curl -sS -X PUT "http://<SERVER_IP>:8080/api/v1/connector-endpoints/cc2-1" \
  -H "Authorization: Bearer <TOKEN>" \
  -H "Content-Type: application/json" \
  -H "If-None-Match: *" \
  -d '{
        "connector": "cc2",
        "address": "<PRINTER_IP>",
        "enabled": true,
        "options": { "access_code": "<ACCESS_CODE>" }
      }'
```

- `cc2-1` is the endpoint's name; pick any lowercase name per printer (`cc2-1`, `cc2-2`, ...).
- `"connector": "cc2"` is the connector name from `config.yaml`, not the driver type.
- **Send `If-None-Match: *` to create.** To change an endpoint later, `GET` it, take its `ETag`, and `PUT` again with `If-Match: <etag>`.
- The web app's add-printer flow can do the same thing if you prefer clicking.

Endpoint options (all strings):

| Option | Default | Meaning |
| --- | --- | --- |
| `access_code` | `123456` | MQTT password and upload token. Always set it. |
| `serial` | discovered over UDP | Set `<SERIAL>` to skip discovery. |
| `http_port` | `80` | Upload port. |
| `colour_max_de` | `30` | Colour check limit (CIE76). `off` disables. See 13. |
| `syslog` | `127.0.0.1:13514` | Where the event log goes. `off` disables. See 15.2. |
| `mac` | derived from the serial | The printer's Wi-Fi MAC, used to match its log lines to the printer. |

Then find the printer and its id:

```sh
curl -s -H "Authorization: Bearer <TOKEN>" http://<SERVER_IP>:8080/api/v1/devices
```

The CC2 shows up as an Elegoo `Centauri_Carbon_2` with its serial. The `id` there is `<DEVICE_ID>`. Within seconds you should see state, temperatures and, with a CANVAS, four slots `0.0`-`0.3` on tool `0`.

## 11. Camera

The CC2 serves MJPEG on port 8080, on any path (640x360, bed and toolhead). Add it as a Connect camera tied to the printer:

```sh
curl -sS -X PUT "http://<SERVER_IP>:8080/api/v1/cameras/cc2-1-cam" \
  -H "Authorization: Bearer <TOKEN>" \
  -H "Content-Type: application/json" \
  -H "If-None-Match: *" \
  -d '{"type":"mjpeg","config":{"printer":"<DEVICE_ID>","stream_url":"http://<PRINTER_IP>:8080/"}}'
```

- Give **only `stream_url`**. The CC2's "snapshot" URL also answers a multipart stream, and the mjpeg adapter refuses a stream where it expects a still. Connect takes stills from the stream.
- Cameras live in the database, not in `config.yaml`.

## 12. Slicing and sending files

**Slicer.** Slice with ElegooSlicer (or OrcaSlicer) using the **Elegoo Centauri Carbon 2** printer profile. The driver reads the file before starting it and refuses with `WRONG_PRINTER` when:

- the G-code's `;printer_model:` (start of file) or `; printer_model = ` (config block at the end) names a printer other than `Elegoo Centauri Carbon 2`, or
- the file name on the printer starts `ECC_` (ElegooSlicer's prefix for the first Centauri Carbon; CC2 files start `ECC2_`).

A CC1 file "runs" on a CC2 but skips its purge and bed-mesh steps. A file that names no printer at all (hand-written, some PrusaSlicer presets) is let through; that path is untested.

**Getting a file to the printer.** Through the web app: upload the G-code to the server's storage, then send it to the printer and start it. Through the API:

```sh
# 1. upload to the server's "local" storage (raw body)
curl -sS -X PUT -H "Authorization: Bearer <TOKEN>" --data-binary @plate.gcode \
  "http://<SERVER_IP>:8080/api/v1/storages/local/content?path=cc2/plate.gcode"

# 2. copy it to the printer's internal storage
curl -sS -X POST -H "Authorization: Bearer <TOKEN>" -H "Content-Type: application/json" \
  -d '{"storage":"local","source":"cc2/plate.gcode","path":"local/plate.gcode"}' \
  "http://<SERVER_IP>:8080/api/v1/devices/<DEVICE_ID>/files"
```

Then start it from the printer's page in the web app. Commands go through `POST /api/v1/devices/<DEVICE_ID>/commands` with `{"verb": ..., "args": {...}}`.

The driver uploads in 1 MiB ranged chunks with an MD5 of the whole file; a 146 MB file took about 21 s over Wi-Fi. The printer has one flat storage (`local`); there are no folders on it.

**Thumbnails.** The preview is the 144x144 PNG the printer extracts from the G-code's thumbnail block. Files sliced in the ElegooSlicer GUI have one. ElegooSlicer's headless CLI (`--slice`) writes none, so those files show no picture; inject a `; THUMBNAIL_BLOCK_START` ... `; THUMBNAIL_BLOCK_END` block after `; HEADER_BLOCK_END` if you need it.

## 13. Colours, filament metadata and the colour check

What the driver compares at print start:

- **The file's filaments** come from the printer's own reading of the file (method 1046, `color_map`): for each filament index `t`, its colour and material name, as the slicer wrote them.
- **The trays** come from the CANVAS (method 2005): each loaded tray's material type and colour, **as the printer reports them**. That colour is the printer's own palette (what you set on the printer screen, or what an Elegoo RFID spool reports), not the exact hex in any filament catalogue.

**The colour check (`COLOUR_NOT_LOADED`).** Before starting, the driver plans which tray each filament prints from (section 14). If any filament would print from a tray whose colour is further than `colour_max_de` from the file's colour (CIE76 Delta E in Lab space, default **30**), the start is **refused** with `COLOUR_NOT_LOADED`, naming the missing colours. Without the check, a missing colour silently prints as "the nearest one". 30 is tuned so yellow on an orange tray is refused but a designer's red runs on the farm's red.

How to fix a refusal:

1. Load the colour the file asks for, or
2. correct the tray's colour on the printer (CANVAS tray settings) if the spool is right but the tray says otherwise, or
3. re-slice with filament colours that match your trays (in the slicer, set each filament's colour to the tray's), or
4. raise `colour_max_de` on the endpoint (e.g. `"60"`), or set it to `"off"` to disable the check (step 10, `If-Match` update).

## 14. Multi-colour: the CANVAS slot map

The CC2's start-print command takes `config.slot_map`, one entry per filament of the file: `{"t": <filament index>, "canvas_id": <unit>, "tray_id": <0..3>}`, the format Elegoo's own client (elegoo-link) sends. The driver builds it:

1. Every **loaded** tray is a candidate.
2. Each filament goes to a tray of the **same material**, closest colour first. A tray whose material only shares the first word (`PLA` against `PLA Matte`) can be used, with a penalty (15 Delta E), so an exact material wins.
3. Each tray is used once while there are enough trays. A file with more filaments than matching trays shares the closest ones.
4. If **any** filament has no loaded tray of its material, the driver sends an **empty** map and the printer picks the trays itself (a map that leaves a filament out would print it from tray 0).
5. The plan is logged (debug) and sent to the event log, so you can see which filament went where.

Connect's own `tool_mapping` argument is not read; the driver's map is what the printer gets. This whole path is unit-tested against a fake printer but has not yet been watched on a real multi-colour print, so check your first one.

## 15. Optional extras

### 15.1 Materials module (spool stock)

The driver publishes `odometer_e` and `odometer_id` on each CANVAS slot (`/tools/0.0` ... `/tools/0.3`): millimetres of filament fed through that slot, integrated from the extruder position against the tray the CANVAS reports as feeding. The materials module turns that into grams and debits the spool **assigned to that slot**.

- Assign a spool to each slot (`0.0`-`0.3`) in the web app, or no debit lands.
- The odometer restarts on every driver reconnect (new `odometer_id`). Filament fed while disconnected is not counted.
- A spool's weight cannot be edited while it is assigned to a tool (`409 SPOOL_ASSIGNED`): unassign, edit, reassign.
- If packages show a diameter of 1 um, apply `0003-materials-...patch` (5.3).
- The Elegoo filament line-up for the catalogue is in [OpenPrintTag database PR #382](https://github.com/OpenPrintTag/openprinttag-database/pull/382). Until it merges, the materials module's `catalogue_url` setting can point at that PR's branch archive.

### 15.2 Prusa printer logs module (event log)

The driver sends state, job, tray, fault and link events as Buddy-style RFC 5424 syslog (components `Link`, `State`, `Job`, `Canvas`, `Fault`) to `127.0.0.1:13514`, inside the container, where the **Prusa printer logs** module (`buddy-debug-logs`) listens. Lines are matched to the printer by MAC: give the endpoint option `mac` the printer's real Wi-Fi MAC, or the driver derives a stable one from the serial and publishes it at `/network/wifi_mac`.

- The module must be installed and allowed to listen (`-approve-listen` when adding it).
- Sending is best effort over UDP. Without the module nothing breaks. Set `syslog` to `off` to stop it.
- Whether the lines show on the logs page has not been confirmed yet.

### 15.3 Metrics

With `:9464` in the wizard, Prometheus can scrape `http://<SERVER_IP>:9464/metrics`. Needs the `observability` build tag (step 6).

### 15.4 Reverse proxy

Behind nginx, Caddy or Traefik: proxy to `<SERVER_IP>:8080`, set `trusted_proxies` (step 7), and raise the proxy's request body limit above `max_upload_size` (a 2 GB cap works well for big multi-colour files). Proxy websockets and long-lived requests (event stream, camera stream) without buffering.

## 16. Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Your Prusa printers vanished after adding `cc2` | `connectors` lists only `cc2` | List `xbuddy` too (step 7), restart. |
| `elegoo-cc2` unknown / connector type not found | Image built without the driver | Check `internal/app/builtin/elegoocc2.go` exists and `go.mod` has the `replace`; rebuild. |
| Server will not start after the wizard turned metrics on | Built without `EXTRA_BUILD_TAGS="observability postgres"` | Rebuild with the tags (step 6). |
| Wizard rejects the metrics address | Bare port | Type `:9464`. |
| CC2 gone after an upgrade | Self-upgrade installed a stock release | `upgrade.enabled: false` in `config.d/setup.yaml`; go back to your own image tag. |
| `CLOUD_MODE` | Printer not in LAN-only mode | Settings -> Network -> LAN Only Mode (step 3.1). |
| `ACCESS_CODE_REFUSED` | Wrong access code | Re-read it on the printer (`I` vs `l`), update the endpoint with `If-Match`. |
| `DEVICE_UNREACHABLE` | Address wrong, printer off or booting, or ports blocked | `nc -vz <PRINTER_IP> 1883`; check the DHCP reservation. Retry is automatic. |
| Endpoint PUT refused | Missing `If-None-Match: *` (create) or `If-Match` (change) | Add the header (step 10). |
| Discovery finds nothing | The CC2 ignores broadcast probes | The driver probes the address unicast; or set the `serial` option. |
| CANVAS slots missing or empty | No trays loaded, or very old driver | Load and confirm trays on the printer. (Firmware sends `auto_refill` as a bool; fixed in this driver.) |
| `COLOUR_NOT_LOADED` | A file colour is more than `colour_max_de` from its tray | Section 13. |
| `WRONG_PRINTER` | File sliced for another printer (or named `ECC_...`) | Re-slice with the Centauri Carbon 2 profile. |
| Upload refused as `FILE_NAME_TAKEN` for every file | Old driver | Fixed; update the driver. |
| Big upload refused | `max_upload_size` or proxy body limit | Raise both (steps 7, 15.4). |
| Job stays PRINTING / outcome "unknown" after it finished | Driver older than the job latch | Update. Jobs that ended before the update stay as they are. |
| No thumbnail on a job | File has no thumbnail block (CLI slice), or the file was deleted from the printer | Section 12. |
| Tools table shows no nozzle / high-flow / hardened | The CC2 does not report them | Expected. |
| Spools never go down | No spool assigned to slots `0.0`-`0.3` | Section 15.1. |
| Prusa printer logs page empty | Module not installed/allowed to listen; or only Buddy printers' own logs expected | Section 15.2. |
| Camera added but no picture | `snapshot_url` set | Use `stream_url` only (step 11). |
| `podman cp`'d files gone | Quadlet recreates the container on restart | Copy again after each restart, or bake it into the image. |
| Speed set to 120 % shows 100 % | The CC2 has four speed modes | The driver picks the nearest of 50/100/150/200 % and reports it as substituted. |
| Resume refused right after pause | The CC2 refuses for ~3 s after a pause | Wait and retry. |

Logs: `journalctl -u prusa-connect -f` (quadlet) or `docker compose logs -f`. With `log.level: debug`, every request to the printer, every answer and every status delta is logged by the driver.

## 17. Updating

**The driver:**

```sh
cd prusa-driver-cc2 && git pull
deploy/build-image.sh ../prusa-connect <NEW_TAG>
sudo sed -i 's/^Image=.*/Image=localhost\/prusa-connect-cc2:<NEW_TAG>/' /etc/containers/systemd/prusa-connect.container
sudo systemctl daemon-reload && sudo systemctl restart prusa-connect
```

Restart while no printer is printing: a restart drops the driver's MQTT session, and the odometer of a running print restarts. Keep the old image; rolling back is putting the old tag back and restarting. Read [CHANGELOG.md](../CHANGELOG.md) for what changed.

**Prusa Connect Local itself:** `git pull` in the checkout, then build. If `0001` no longer applies, `build-image.sh` stops and says so: redo the four edits in 5.2 by hand (they are small), or stay on the last commit that worked. Never turn the self-upgrade on.

## 18. Known gaps

- Pause, resume, stop, temperature/speed/home commands, the slot map, the colour check and the wrong-printer guard are implemented and tested against a fake printer, but not yet watched on hardware.
- CANVAS load / unload / edit tray (methods 2001-2004) are not exposed as commands.
- Uploads finish with a warning instead of reading the file list back to confirm.
- Nozzle diameter, high-flow and hardened nozzle are never reported by the CC2, so the Tools table leaves them empty.
- Temperature ceilings (nozzle 350 C, bed 110 C) come from the Centauri Carbon line, not CC2 measurements.
- No AI failure detection (Connect Local has none for any printer).
- Prints that ended before the job-latch fix stay PRINTING/unknown in the job list.
- The driver must be compiled into the server until upstream ships out-of-process drivers.

The dated investigation notes, with evidence: [2026-12-02-cc2-gaps.md](2026-12-02-cc2-gaps.md).
