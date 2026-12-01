# Sentinel system flow

This diagram shows the current software and the documented Pi/ESP32 integration contract. The real-device paths have not yet been verified with hardware.

```mermaid
flowchart LR
    subgraph Door["At the door (teammate owned)"]
        ESP[ESP32<br/>motion, reed, vibration sensors<br/>lock actuator]
        PI[Raspberry Pi<br/>camera, face recognition<br/>distance and light sensors]
    end

    MQTT[Public MQTT broker<br/>test.mosquitto.org]

    subgraph App[Sentinel application]
        WEB[Next.js dashboard]
        API[Go HTTP API and MQTT client]
        DB[(PostgreSQL / TimescaleDB<br/>readings, events, photos, faces)]
        FACE[Python face service<br/>enrollment embeddings]
    end

    GEMINI[Gemini<br/>optional photo analysis]
    NTFY[ntfy<br/>optional lockout alert]

    ESP -->|motion, door, vibration, alerts| MQTT
    PI -->|distance, light, access events, face sync status| MQTT
    PI -->|automatic unlock command| MQTT
    MQTT -->|sensor readings, events, sync status| API
    API -->|manual lock/unlock and retained face gallery| MQTT
    MQTT -->|expiring lock/unlock command| ESP
    MQTT -->|face gallery snapshot| PI

    PI -->|HTTP photo upload with event ID| API
    WEB <-->|HTTP /api/v1| API
    API <-->|store and read| DB
    API <-->|enrollment photos / embeddings| FACE
    API -->|eligible visitor photo, when enabled| GEMINI
    API -->|lockout notification, when configured| NTFY
```

- All MQTT topics use the same unique `MQTT_TOPIC_PREFIX`. The browser uses HTTP and does not connect to MQTT.
- The API combines fresh sensor values into a history row every five seconds. It associates Pi photo uploads with MQTT access events by event ID.
- A manual command is reported as **sent** after the broker confirms publication; the API does not verify ESP32 execution. The Pi can also publish an automatic unlock command. Action commands are not retained.
- Enrollment produces a complete, retained face gallery for the Pi. The Pi reports the applied version through `door/faces/status`.
- Gemini analysis is off by default. When enabled, it applies to photos for `lockout`, `spoof`, or `loiter` events. Configured ntfy alerts apply to `lockout` events.

See [MQTT topics](mqtt-topics.md) and the [Pi integration handoff](pi-team-handoff.md) for message details.
