package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse/paho.mqtt.golang"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type StoredReading struct {
	ID           string                          `json:"id"`
	Source       string                          `json:"source"`
	Sensor       string                          `json:"sensor,omitempty"`
	DeviceID     string                          `json:"device_id,omitempty"`
	BootID       string                          `json:"boot_id,omitempty"`
	Seq          *int64                          `json:"seq,omitempty"`
	UptimeMS     *int64                          `json:"uptime_ms,omitempty"`
	Simulated    *bool                           `json:"simulated,omitempty"`
	Valid        *bool                           `json:"valid,omitempty"`
	SensorError  *string                         `json:"error,omitempty"`
	Payload      json.RawMessage                 `json:"payload,omitempty"`
	Samples      map[string]SensorSnapshotSample `json:"samples,omitempty"`
	DoorOpen     *bool                           `json:"door_open"`
	LockState    *string                         `json:"lock_state"`
	Presence     *bool                           `json:"presence"`
	Motion       *bool                           `json:"motion"`
	Vibration    *bool                           `json:"vibration"`
	TemperatureC *float64                        `json:"temperature_c"`
	DistanceMM   *float64                        `json:"distance_mm"`
	LightLux     *float64                        `json:"light_lux"`
	RecordedAt   time.Time                       `json:"recorded_at"`
	ReceivedAt   time.Time                       `json:"received_at"`
}
type App struct {
	db            *pgxpool.Pool
	mqtt          mqtt.Client
	prefix        string
	mu            sync.RWMutex
	facePublishMu sync.Mutex
	latest        map[string]StoredReading
}

func main() {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, env("DATABASE_URL", "postgres://smartdoor:local-dev-only@localhost:5432/smartdoor?sslmode=disable"))
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if err := migrate(ctx, pool); err != nil {
		log.Fatal(err)
	}
	prefix := strings.Trim(os.Getenv("MQTT_TOPIC_PREFIX"), "/")
	if len(prefix) < 12 || prefix == "school-demo" || strings.Contains(prefix, "replace") || strings.ContainsAny(prefix, "+# ") {
		log.Fatal("set a unique MQTT_TOPIC_PREFIX")
	}
	ntfyTopic, err := scanFailureNtfyTopicFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	a := &App{db: pool, prefix: prefix, latest: map[string]StoredReading{}}
	if err := a.restoreLatest(ctx); err != nil {
		log.Fatal(err)
	}
	if _, err := a.db.Exec(ctx, `UPDATE face_enrollments SET status='failed',error='Processing interrupted. Please retry.' WHERE status='pending'`); err != nil {
		log.Fatal(err)
	}
	go a.logSnapshots(ctx)
	go a.visitorWorker(ctx)
	if ntfyTopic != "" {
		go a.scanFailureNtfyWorker(ctx, ntfyTopic)
	}
	a.connectMQTT()
	r := chi.NewRouter()
	r.Get("/health/live", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r.Get("/health/ready", a.ready)
	r.Get("/docs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Smart Door API</title></head><body><script id="api-reference" data-url="/openapi.json"></script><script src="https://cdn.jsdelivr.net/npm/@scalar/api-reference"></script></body></html>`))
	})
	r.Get("/openapi.json", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, "contracts/openapi.json") })
	r.Get("/api/v1/devices/door-01/state", a.state)
	r.Get("/api/v1/devices/door-01/readings", a.readings)
	r.Post("/api/v1/devices/door-01/commands", a.createCommand)
	r.Get("/api/v1/devices/door-01/events", a.events)
	r.Post("/api/v1/snapshots", a.uploadVisitorPhoto)
	r.Get("/api/v1/snapshots/{id}", a.visitorPhoto)
	r.Get("/api/v1/trusted-people", a.listPeople)
	r.Post("/api/v1/trusted-people", a.createPerson)
	r.Delete("/api/v1/trusted-people/{id}", a.deletePerson)
	r.Post("/api/v1/trusted-people/{id}/enrollments", a.startEnrollment)
	r.Get("/api/v1/enrollments/{id}", a.enrollmentStatus)
	r.Get("/api/v1/faces/sync", a.faceStatus)
	r.Post("/api/v1/faces/sync", a.syncFaces)
	log.Printf("API listening on %s", env("API_ADDR", ":8080"))
	log.Fatal(http.ListenAndServe(env("API_ADDR", ":8080"), cors(r)))
}

func migrate(ctx context.Context, db *pgxpool.Pool) error {
	files, err := filepath.Glob("migrations/*.sql")
	if err != nil {
		return err
	}
	for _, file := range files {
		sql, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		for _, statement := range strings.Split(string(sql), ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err = db.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
	}
	return nil
}
func (a *App) connectMQTT() {
	clientID := env("MQTT_CLIENT_ID", "smart-door-api-local")
	opts := mqtt.NewClientOptions().AddBroker(env("MQTT_URL", "ssl://test.mosquitto.org:8886")).SetClientID(clientID).SetAutoReconnect(true).SetConnectRetry(true).SetConnectRetryInterval(2 * time.Second)
	opts.SetOnConnectHandler(func(c mqtt.Client) {
		for _, topic := range []string{"sensor/motion", "sensor/door", "sensor/distance", "sensor/light", "sensor/vibration", "door/node/alert", "door/access/event", "door/faces/status"} {
			if token := c.Subscribe(a.topic(topic), 1, a.handleMQTT); token.Wait() && token.Error() != nil {
				log.Printf("subscribe %s: %v", topic, token.Error())
			}
		}
		a.publishFaceSnapshot()
	})
	a.mqtt = mqtt.NewClient(opts)
	go func() {
		token := a.mqtt.Connect()
		token.Wait()
		if token.Error() != nil {
			log.Printf("MQTT connect: %v", token.Error())
		}
	}()
}
func (a *App) topic(s string) string { return a.prefix + "/" + s }
func (a *App) handleMQTT(_ mqtt.Client, m mqtt.Message) {
	if strings.HasSuffix(m.Topic(), "/faces/status") {
		a.handleFaceStatus(m.Payload())
		return
	}
	if strings.HasSuffix(m.Topic(), "/access/event") || strings.HasSuffix(m.Topic(), "/node/alert") {
		a.handleEvent(m.Topic(), m.Payload())
		return
	}
	if !strings.HasPrefix(m.Topic(), a.topic("sensor/")) {
		return
	}
	reading, err := parseSensorReading(strings.TrimPrefix(m.Topic(), a.topic("sensor/")), m.Payload(), time.Now().UTC())
	if err != nil {
		log.Printf("invalid sensor reading on %s: %v", m.Topic(), err)
		return
	}
	a.updateLatest(reading)
}
func (a *App) updateLatest(reading StoredReading) {
	a.mu.Lock()
	defer a.mu.Unlock()
	previous, ok := a.latest[reading.Sensor]
	if !ok || (previous.DeviceID == reading.DeviceID && previous.BootID == reading.BootID && previous.Seq != nil && reading.Seq != nil && *reading.Seq > *previous.Seq) || ((previous.DeviceID != reading.DeviceID || previous.BootID != reading.BootID) && reading.ReceivedAt.After(previous.ReceivedAt)) {
		a.latest[reading.Sensor] = reading
	}
}

// nodeOnlineLocked reads latest while the caller holds a.mu.
func (a *App) nodeOnlineLocked() bool {
	for _, reading := range a.latest {
		if reading.Source == "node" && time.Since(reading.ReceivedAt) < 30*time.Second {
			return true
		}
	}
	return false
}
func (a *App) ready(w http.ResponseWriter, r *http.Request) {
	if a.db.Ping(r.Context()) != nil || a.mqtt == nil || !a.mqtt.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "dependency unavailable")
		return
	}
	w.WriteHeader(http.StatusOK)
}
func (a *App) state(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	values := make([]StoredReading, 0, len(a.latest))
	for _, v := range a.latest {
		values = append(values, v)
	}
	online := a.nodeOnlineLocked()
	a.mu.RUnlock()
	attempt, err := a.latestAttempt(r.Context())
	if err != nil {
		writeError(w, 500, "could not read latest attempt")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]any{"door_id": "door-01", "online": online, "mqtt_connected": a.mqtt != nil && a.mqtt.IsConnected(), "readings": values, "latest_attempt": attempt})
}
func (a *App) readings(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 || limit > 1000 {
		limit = 500
	}
	from, to, source := r.URL.Query().Get("from"), r.URL.Query().Get("to"), r.URL.Query().Get("source")
	if source != "" && source != "combined" {
		writeError(w, 400, "source must be combined")
		return
	}
	rows, err := a.db.Query(r.Context(), `SELECT id::text,source,door_open,lock_state,presence,temperature_c,distance_mm,light_lux,recorded_at,received_at,COALESCE(sensor,''),COALESCE(device_id,''),COALESCE(boot_id,''),seq,uptime_ms,simulated,valid,motion,vibration,sensor_error,payload,samples FROM readings WHERE ($1='' OR recorded_at >= $1::timestamptz) AND ($2='' OR recorded_at <= $2::timestamptz) AND ($4='' OR source=$4) ORDER BY recorded_at DESC LIMIT $3`, from, to, limit, source)
	if err != nil {
		writeError(w, 500, "could not read history")
		return
	}
	defer rows.Close()
	result := []StoredReading{}
	for rows.Next() {
		var x StoredReading
		var samples []byte
		if err = rows.Scan(&x.ID, &x.Source, &x.DoorOpen, &x.LockState, &x.Presence, &x.TemperatureC, &x.DistanceMM, &x.LightLux, &x.RecordedAt, &x.ReceivedAt, &x.Sensor, &x.DeviceID, &x.BootID, &x.Seq, &x.UptimeMS, &x.Simulated, &x.Valid, &x.Motion, &x.Vibration, &x.SensorError, &x.Payload, &samples); err != nil {
			writeError(w, 500, "could not read history")
			return
		}
		if len(samples) > 0 && json.Unmarshal(samples, &x.Samples) != nil {
			writeError(w, 500, "could not read history")
			return
		}
		x.RecordedAt = x.RecordedAt.UTC()
		x.ReceivedAt = x.ReceivedAt.UTC()
		result = append(result, x)
	}
	if rows.Err() != nil {
		writeError(w, 500, "could not read history")
		return
	}
	jsonResponse(w, http.StatusOK, result)
}
func (a *App) createCommand(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body) != nil || (body.Action != "lock" && body.Action != "unlock") {
		writeError(w, 400, "action must be lock or unlock")
		return
	}
	if a.mqtt == nil || !a.mqtt.IsConnected() {
		writeError(w, 503, "MQTT broker is unavailable")
		return
	}
	id := newUUID()
	payload, _ := json.Marshal(map[string]any{"id": id, "action": body.Action, "origin": "manual", "expires_at": time.Now().UTC().Add(10 * time.Second)})
	t := a.mqtt.Publish(a.topic("door/cmd/lock"), 1, false, payload)
	if !t.WaitTimeout(2*time.Second) || t.Error() != nil {
		writeError(w, 503, "could not publish command")
		return
	}
	if body.Action == "unlock" {
		confirmedAt := time.Now().UTC()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := a.db.Exec(ctx, `INSERT INTO events(id,source,kind,payload,recorded_at,received_at) VALUES($1,'manual','unlock',$2,$3,$3)`, id, payload, confirmedAt); err != nil {
			log.Printf("record manual unlock %s: %v", id, err)
			writeError(w, 500, "Unlock command was published, but attempt reset could not be saved")
			return
		}
	}
	jsonResponse(w, http.StatusAccepted, map[string]string{"message": "Command sent"})
}
func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, status int, msg string) {
	jsonResponse(w, status, map[string]string{"error": msg})
}
func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func newUUID() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "http://localhost:3000" || origin == "http://127.0.0.1:3000" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
