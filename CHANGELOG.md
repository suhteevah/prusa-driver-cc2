# Changelog

What an operator sees change when they upgrade this driver, newest release
first. `Version` in `doc()` is the newest heading below.

Write the entry in the same change as the code. One bullet per behaviour a
person outside this repository can observe: a configuration key, a capability,
a refusal code, what the printer now does. Name the key and the code, never a
function or a file.

## 0.1.0 - unreleased

### Added

- `type: elegoo-cc2` selects this driver on a connector.
- The setting `timeout` bounds one request to the printer.
- The capabilities `core.command.send_state_info` and
  `core.command.set_nozzle_temperature`.
- `/job/state` and a latched job: a print's id, path, last progress and
  times, and `/job/outcome` stay in the state tree after the printer goes idle,
  until the next print starts. Finished prints now close as `finished` (100 %)
  instead of `unknown`; a print that ends with no terminal word closes at once
  as `unknown` instead of staying PRINTING.
- `/tools/0.0`-`/tools/0.3` `odometer_e` and `odometer_id`: millimetres of
  filament fed through each CANVAS slot this session, so the materials module
  debits the spool assigned to each slot.
- Files on the printer's internal storage (`local`): list, one file's facts
  with its 144x144 thumbnail as the preview, and `core.command.delete_file`.
- Uploads from Connect to the printer (1 MiB ranged HTTP PUTs).
- A shipped capability profile for the Centauri Carbon 2 on firmware
  02.01.01.13 (needs the host to read a driver's profile file; see
  `deploy/patches/0001-core-elegoo-cc2-driver.patch`).
- The refusal `WRONG_PRINTER`: a file whose G-code says it was sliced for
  another printer (or whose ElegooSlicer name starts `ECC_`, the first
  Centauri Carbon) is not started.
- Start print sends a `slot_map`: each filament of the file goes to a loaded
  CANVAS tray of the same material, closest colour first. When a filament has
  no tray of its material, the map is empty and the printer picks.
- The refusal `COLOUR_NOT_LOADED` and the endpoint option `colour_max_de`
  (CIE76 distance, default 30, `off` disables): a start is refused when a
  filament's colour is further than that from the tray it would print from.
- The event log: state, job, tray, fault and link events go as Buddy-form
  syslog to the Prusa printer logs module. Endpoint options `syslog`
  (host:port, default `127.0.0.1:13514`, or `off`) and `mac` (the printer's
  Wi-Fi MAC; without it a stable locally administered MAC is derived from the
  serial). `/network/wifi_mac` and `/network/wifi_ipv4` are published.

### Fixed

- The CANVAS reading on real firmware, which sends `auto_refill` as a boolean.
- Every upload was refused as `FILE_NAME_TAKEN`: a name the printer does not
  hold now reads as no file, not as the root folder.
