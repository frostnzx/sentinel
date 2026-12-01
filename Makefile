-include .env

MQTT_HOST ?= test.mosquitto.org
MQTT_PORT ?= 1883
API_BASE_URL ?= http://localhost:8080/api/v1
PHOTO_DIR ?= $(HOME)/Downloads
PHOTO_PATH ?= $(PHOTO_DIR)/fight1.jpg

.PHONY: generate generate-go generate-ts publish-dev-sensors publish-dev-events publish-dev-failed-scan

generate: generate-go generate-ts

generate-go:
	cd backend && go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.4.1 --config oapi-codegen.yaml ../contracts/openapi.json

generate-ts:
	cd frontend && npm run generate:api

publish-dev-sensors:
	@test -n "$(MQTT_TOPIC_PREFIX)" || (echo "Set MQTT_TOPIC_PREFIX in .env" >&2; exit 1)
	@command -v mosquitto_pub >/dev/null || (echo "mosquitto_pub is required" >&2; exit 1)
	@mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 0 -t "$(MQTT_TOPIC_PREFIX)/sensor/motion" -m "{\"device_id\":\"esp32-94C3C14EB580\",\"boot_id\":\"dev-motion-$$(date +%s%N)\",\"seq\":1,\"uptime_ms\":1000,\"simulated\":true,\"value\":true,\"valid\":true,\"raw\":1}"
	@mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 0 -t "$(MQTT_TOPIC_PREFIX)/sensor/door" -m "{\"device_id\":\"esp32-94C3C14EB580\",\"boot_id\":\"dev-door-$$(date +%s%N)\",\"seq\":1,\"uptime_ms\":1000,\"simulated\":true,\"value\":null,\"valid\":false,\"raw\":1,\"meaning\":\"door_open\",\"error\":\"reed_not_calibrated\"}"
	@mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 0 -t "$(MQTT_TOPIC_PREFIX)/sensor/vibration" -m "{\"device_id\":\"esp32-94C3C14EB580\",\"boot_id\":\"dev-vibration-$$(date +%s%N)\",\"seq\":1,\"uptime_ms\":1000,\"simulated\":true,\"value\":true,\"valid\":true,\"pulses\":1,\"window_ms\":1000}"
	@mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 0 -t "$(MQTT_TOPIC_PREFIX)/sensor/distance" -m "{\"device_id\":\"pi5-gateway\",\"boot_id\":\"dev-distance-$$(date +%s%N)\",\"seq\":1,\"ts\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)\",\"uptime_ms\":1000,\"simulated\":true,\"value\":85.0,\"valid\":true,\"unit\":\"mm\"}"
	@mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 0 -t "$(MQTT_TOPIC_PREFIX)/sensor/light" -m "{\"device_id\":\"pi5-gateway\",\"boot_id\":\"dev-light-$$(date +%s%N)\",\"seq\":1,\"ts\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)\",\"uptime_ms\":1000,\"simulated\":true,\"value\":32.5,\"valid\":true,\"unit\":\"lux\"}"
	@echo "Published development sensor readings to $(MQTT_TOPIC_PREFIX)/sensor/*"

publish-dev-events:
	@test -n "$(MQTT_TOPIC_PREFIX)" || (echo "Set MQTT_TOPIC_PREFIX in .env" >&2; exit 1)
	@command -v mosquitto_pub >/dev/null || (echo "mosquitto_pub is required" >&2; exit 1)
	@command -v uuidgen >/dev/null || (echo "uuidgen is required" >&2; exit 1)
	@command -v curl >/dev/null || (echo "curl is required" >&2; exit 1)
	@for i in 1 2 3 4 5 6; do test -r "$(PHOTO_DIR)/fight$$i.jpg" || { echo "Missing $(PHOTO_DIR)/fight$$i.jpg" >&2; exit 1; }; done
	@for i in 1 2 3 4 5 6; do \
		case $$i in 1|4) kind=lockout ;; 2|5) kind=spoof ;; 3|6) kind=loiter ;; esac; \
		id=$$(uuidgen); recorded_at=$$(date -u +%Y-%m-%dT%H:%M:%SZ); \
		mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 1 -t "$(MQTT_TOPIC_PREFIX)/door/access/event" -m "{\"id\":\"$$id\",\"kind\":\"$$kind\",\"recorded_at\":\"$$recorded_at\",\"device_id\":\"pi5-gateway\",\"simulated\":true}" || exit 1; \
		seen=; for attempt in 1 2 3 4 5 6 7 8 9 10; do \
			if curl -fsS --max-time 3 "$(API_BASE_URL)/devices/door-01/events" 2>/dev/null | grep -Fq "$$id"; then seen=1; break; fi; \
			sleep 1; \
		done; \
		test -n "$$seen" || { echo "API did not receive $$kind event $$id; check its MQTT subscription" >&2; exit 1; }; \
		curl -fsS --max-time 30 -F "event_id=$$id" -F "image=@$(PHOTO_DIR)/fight$$i.jpg;type=image/jpeg" "$(API_BASE_URL)/snapshots" >/dev/null || { echo "Could not upload fight$$i.jpg for event $$id" >&2; exit 1; }; \
		echo "Published Pi $$kind access event with fight$$i.jpg: $$id"; \
	done

publish-dev-failed-scan:
	@test -n "$(MQTT_TOPIC_PREFIX)" || (echo "Set MQTT_TOPIC_PREFIX in .env" >&2; exit 1)
	@command -v mosquitto_pub >/dev/null || (echo "mosquitto_pub is required" >&2; exit 1)
	@command -v uuidgen >/dev/null || (echo "uuidgen is required" >&2; exit 1)
	@command -v curl >/dev/null || (echo "curl is required" >&2; exit 1)
	@test -r "$(PHOTO_PATH)" || (echo "Missing $(PHOTO_PATH)" >&2; exit 1)
	@id=$$(uuidgen); recorded_at=$$(date -u +%Y-%m-%dT%H:%M:%SZ); \
		mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 1 -t "$(MQTT_TOPIC_PREFIX)/door/access/event" -m "{\"id\":\"$$id\",\"kind\":\"granted\",\"recorded_at\":\"$$recorded_at\"}" || exit 1
	@sleep 2
	@for attempt in 1 2 3; do \
		id=$$(uuidgen); recorded_at=$$(date -u +%Y-%m-%dT%H:%M:%SZ); kind=denied; \
		if test "$$attempt" -eq 2; then kind=spoof; fi; \
		if test "$$attempt" -eq 3; then kind=lockout; fi; \
		mosquitto_pub -h "$(MQTT_HOST)" -p "$(MQTT_PORT)" -q 1 -t "$(MQTT_TOPIC_PREFIX)/door/access/event" -m "{\"id\":\"$$id\",\"kind\":\"$$kind\",\"recorded_at\":\"$$recorded_at\"}" || exit 1; \
		if test "$$attempt" -eq 3; then curl -fsS --max-time 30 -F "event_id=$$id" -F "image=@$(PHOTO_PATH)" "$(API_BASE_URL)/snapshots" >/dev/null || exit 1; fi; \
		echo "Published simulated $$kind attempt $$attempt: $$id"; \
		if test "$$attempt" -lt 3; then sleep 2; fi; \
	done
