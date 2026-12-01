# MQTT topics and payloads

The Pi, ESP32, and API use the same unique `{MQTT_TOPIC_PREFIX}/` on `test.mosquitto.org`. The browser uses HTTP. Local Mosquitto and the simulator run only with the `sim` Compose profile.

## Complete topic inventory

Every topic below is `<MQTT_TOPIC_PREFIX>/<topic suffix>`. These are the 11 topic suffixes in the current integration contract and simulator; Pi and ESP32 implementations are teammate-owned.

| Topic suffix | Publisher → subscriber | Retained | Purpose |
|---|---|---:|---|
| `sensor/motion` | ESP32 → API | No | Motion state |
| `sensor/door` | ESP32 → API | No | Reed contact / door position |
| `sensor/vibration` | ESP32 → API | No | Vibration state |
| `sensor/distance` | Pi → API | No | Distance in millimetres |
| `sensor/light` | Pi → API | No | Illuminance in lux |
| `door/node/alert` | Edge node → API | No | PIR, vibration, or tamper alert |
| `door/access/event` | Pi → API | No | Face-scan outcome and security event, including failed scans |
| `door/faces/status` | Pi → API | No | Applied gallery version or synchronization error |
| `door/cmd/lock` | API or Pi → ESP32 | **No** | Expiring manual lock/unlock or automatic unlock command |
| `door/faces/sync` | API → Pi | Yes | Complete face-gallery snapshot |
| `door/cmd/result` | ESP32/simulator → optional consumers | No | Optional execution result; the API does not subscribe |

The simulator stands in for the Pi and ESP32 on their sensor, command, and face-sync topics. `door/cmd/result` is published by the simulator but is not consumed by the API. The older `door/node/state` and `door/gateway/telemetry` names in the project plan were replaced by the five `sensor/*` topics above. Visitor photos use HTTP `POST /api/v1/snapshots`, not MQTT.

Sensor messages carry `device_id`, `boot_id`, `seq`, `simulated`, `valid`, and `value`. The ESP32 sends `uptime_ms` without a wall-clock timestamp, so the API uses receipt time for its sensor timestamp. The Pi sends UTC `ts` as its sensor timestamp; the API also tracks server receipt time. A valid door `value: true` means closed, and `false` means open. While the reed sensor is uncalibrated, the door status uses `raw: 0` for closed and `raw: 1` for open and still exposes the calibration error. Other invalid readings remain unknown. The API ignores duplicate or older sensor sequences and writes one combined readings-history row at each UTC-aligned five-second boundary while any sensor is fresh. Values older than 30 seconds are null; the `samples` object records each included sensor's validity, error, device identity, sequence, and timestamps. The row's `recorded_at` is the interval boundary and `received_at` is the write time. Existing per-message history remains queryable until the 30-day retention policy removes it. Commands include a UUID, action, and UTC expiry. Devices must reject expired or previously executed IDs. Action commands are never retained.

The Pi sends `origin: "auto"` on automatic unlock; the API sends `origin: "manual"` on manual commands. The API responds to a manual HTTP request once the broker confirms publication; it does not wait for `door/cmd/result` or track command outcomes. After a confirmed manual Unlock, it stores a `manual`/`unlock` event to reset the dashboard count; that event also appears in Access History. Devices may still publish results for other consumers. Face sync is a complete retained JSON object with `version`, `model_version`, and `people`; each person has an ID, name, and 2–5 embeddings of 128 numbers. An empty `people` list clears the cache. The Pi acknowledges with `{"version":1,"status":"applied"}` or `{"version":1,"status":"error","error":"reason"}`.

The Pi publishes non-retained, QoS 1 access events with `id`, `kind`, and UTC `recorded_at`. The API counts consecutive `denied` and `spoof` events as failed attempts, up to three. `granted` resets the count to 0/3; `lockout` represents the third failed attempt and stays at 3/3 until a manual Unlock command is confirmed by the broker. At startup with no access events, and after a confirmed manual Unlock until the next Pi event, Overview shows 0/0. The API stores a manual unlock marker so this state survives a page refresh. Events are counted in server receipt order, and duplicate UUIDs are ignored. When `NTFY_TOPIC` is set, the backend sends one ntfy phone alert per new `lockout` event. If the Pi uploads a photo with the lockout UUID, the alert includes it when available; otherwise it sends text after 15 seconds. Other access kinds do not trigger this alert.

```json
{"id":"0baf0e32-239a-4f98-b345-9a0fd4b0cd1f","kind":"denied","recorded_at":"2026-12-01T11:00:21Z"}
```

Example ESP32 motion, invalid door, and vibration readings (in topic order):

```json
{"device_id":"esp32-94C3C14EB580","boot_id":"DD088E1F","seq":507,"uptime_ms":169823,"simulated":false,"value":false,"valid":true,"raw":0}
{"device_id":"esp32-94C3C14EB580","boot_id":"DD088E1F","seq":508,"uptime_ms":170820,"simulated":false,"value":null,"valid":false,"raw":1,"meaning":"door_open","error":"reed_not_calibrated"}
{"device_id":"esp32-94C3C14EB580","boot_id":"DD088E1F","seq":509,"uptime_ms":170822,"simulated":false,"value":false,"valid":true,"pulses":0,"window_ms":1001}
```

Example Pi distance and light readings:

```json
{"device_id":"pi5-gateway","boot_id":"0c0cbfaa","seq":165,"ts":"2026-11-24T08:19:26.160+00:00","uptime_ms":82049,"simulated":false,"value":68.0,"valid":true,"unit":"mm"}
{"device_id":"pi5-gateway","boot_id":"0c0cbfaa","seq":166,"ts":"2026-11-24T08:19:26.161+00:00","uptime_ms":82049,"simulated":false,"value":17.5,"valid":true,"unit":"lux"}
```

Example optional `door/cmd/result` message:

```json
{"id":"command-uuid","status":"succeeded","message":"Unlock command executed","recorded_at":"2026-01-02T03:04:06Z"}
```
