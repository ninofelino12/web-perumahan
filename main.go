package main

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed web/*
var webFS embed.FS

//go:embed migrations/*
var migFS embed.FS

var (
	port   = envInt("PORT", 8080)
	dbURL  = firstEnv("NEON_DATABASE_URL", "DATABASE_URL")
	secret = firstEnv("SESSION_SECRET", "dev-secret-change-me")
)

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

var (
	dbPool    *pgxpool.Pool
	dbInitErr error
)

func initDB() {
	if dbURL == "" {
		dbInitErr = fmt.Errorf("database url not configured")
		return
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		dbInitErr = err
		return
	}
	cfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		dbInitErr = err
		return
	}
	if err := pool.Ping(context.Background()); err != nil {
		dbInitErr = err
		pool.Close()
		return
	}
	dbPool = pool
	// run migrations
	runMigrations(pool)
}

func runMigrations(pool *pgxpool.Pool) {
	entries, err := migFS.ReadDir("migrations")
	if err != nil {
		log.Printf("migration dir err: %v", err)
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := migFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			log.Printf("read mig err: %v", err)
			continue
		}
		if _, err := pool.Exec(context.Background(), string(b)); err != nil {
			log.Printf("migration %s err: %v", e.Name(), err)
		} else {
			log.Printf("migration %s applied", e.Name())
		}
	}
}

func getDB() (*pgxpool.Pool, error) {
	if dbInitErr != nil {
		return nil, dbInitErr
	}
	if dbPool == nil {
		return nil, fmt.Errorf("db not initialized")
	}
	return dbPool, nil
}

// ---------- auth ----------
type authUser struct {
	ID   string
	Role string
	Name string
}

func hashPass(p string) string {
	h := sha256.Sum256([]byte(p))
	return hex.EncodeToString(h[:])
}

func makeToken(u authUser) string {
	payload := fmt.Sprintf("%s|%s|%s|%d", u.ID, u.Role, u.Name, time.Now().Unix())
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	raw := payload + "|" + sig
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

func parseToken(tok string) (authUser, bool) {
	b, err := base64.StdEncoding.DecodeString(tok)
	if err != nil {
		return authUser{}, false
	}
	parts := strings.Split(string(b), "|")
	if len(parts) != 5 {
		return authUser{}, false
	}
	payload := strings.Join(parts[:4], "|")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(parts[4])) {
		return authUser{}, false
	}
	// expiry 7 days
	ts, _ := strconv.ParseInt(parts[3], 10, 64)
	if time.Now().Unix()-ts > 7*24*3600 {
		return authUser{}, false
	}
	return authUser{ID: parts[0], Role: parts[1], Name: parts[2]}, true
}

func authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		if !strings.HasPrefix(h, "Bearer ") {
			writeJSON(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		u, ok := parseToken(strings.TrimPrefix(h, "Bearer "))
		if !ok {
			writeJSON(w, 401, map[string]string{"error": "invalid token"})
			return
		}
		ctx := context.WithValue(r.Context(), "user", u)
		next(w, r.WithContext(ctx))
	}
}

func adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		u := r.Context().Value("user").(authUser)
		if u.Role != "admin" {
			writeJSON(w, 403, map[string]string{"error": "forbidden"})
			return
		}
		next(w, r)
	})
}

func salesOrAdmin(next http.HandlerFunc) http.HandlerFunc {
	return authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		u := r.Context().Value("user").(authUser)
		if u.Role != "admin" && u.Role != "sales" && u.Role != "guest" {
			writeJSON(w, 403, map[string]string{"error": "forbidden"})
			return
		}
		next(w, r)
	})
}

func currentUser(r *http.Request) authUser {
	if v := r.Context().Value("user"); v != nil {
		return v.(authUser)
	}
	return authUser{}
}

// ---------- helpers ----------
func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func readJSON(r *http.Request, v interface{}) error {
	return json.NewDecoder(r.Body).Decode(v)
}

func uuidStr(s string) bool {
	// basic check
	if len(s) != 36 {
		return false
	}
	return true
}

// ---------- handlers: auth ----------
func guestLoginHandler(w http.ResponseWriter, r *http.Request) {
	tok := makeToken(authUser{ID: "guest", Role: "guest", Name: "Guest"})
	writeJSON(w, 200, map[string]interface{}{"token": tok, "user": map[string]string{"id": "guest", "role": "guest", "name": "Guest"}})
}

func loginHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	var id, role, name, hash string
	err = db.QueryRow(context.Background(), `SELECT id::text, role, name, password_hash FROM house.house_users WHERE username=$1 AND active=TRUE`, body.Username).Scan(&id, &role, &name, &hash)
	if err != nil {
		writeJSON(w, 401, map[string]string{"error": "invalid credentials"})
		return
	}
	if hash != hashPass(body.Password) {
		writeJSON(w, 401, map[string]string{"error": "invalid credentials"})
		return
	}
	tok := makeToken(authUser{ID: id, Role: role, Name: name})
	writeJSON(w, 200, map[string]interface{}{"token": tok, "user": map[string]string{"id": id, "role": role, "name": name}})
}

// ---------- handlers: areas/leaflet ----------
func leafletAreasHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	rows, err := db.Query(context.Background(), `SELECT id::text, name, COALESCE(address,''), COALESCE(description,''), COALESCE(cover_image,''), center_lat, center_lng, geojson FROM house.house_areas WHERE active=TRUE ORDER BY sequence, name`)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()
	features := []map[string]interface{}{}
	for rows.Next() {
		var id, name, addr, desc, cover string
		var lat, lng *float64
		var geojson []byte
		if err := rows.Scan(&id, &name, &addr, &desc, &cover, &lat, &lng, &geojson); err != nil {
			continue
		}
		// units
		urows, _ := db.Query(context.Background(), `SELECT id::text, COALESCE(code,''), name, COALESCE(type_name,''), land_area, building_area, bedrooms, bathrooms, price, floor_plan_img, gallery_imgs, state FROM house.house_units WHERE area_id=$1 AND active=TRUE ORDER BY sequence, name`, id)
		units := []map[string]interface{}{}
		avail := 0
		for urows.Next() {
			var uid, code, uname, tname string
			var land, build *float64
			var bed, bath *int
			var price float64
			var fp *string
			var gallery []byte
			var state string
			urows.Scan(&uid, &code, &uname, &tname, &land, &build, &bed, &bath, &price, &fp, &gallery, &state)
			if state == "available" {
				avail++
			}
			g := []interface{}{}
			if gallery != nil {
				json.Unmarshal(gallery, &g)
			}
			units = append(units, map[string]interface{}{
				"id": uid, "code": code, "name": uname, "type_name": tname,
				"land_area": land, "building_area": build, "bedrooms": bed, "bathrooms": bath,
				"price": price, "floor_plan_img": fp, "gallery_imgs": g, "state": state,
			})
		}
		urows.Close()

		// geometry
		var geom interface{}
		if geojson != nil {
			json.Unmarshal(geojson, &geom)
		}
		if geom == nil && lat != nil && lng != nil {
			geom = map[string]interface{}{"type": "Point", "coordinates": []float64{*lng, *lat}}
		}
		features = append(features, map[string]interface{}{
			"type": "Feature",
			"geometry": geom,
			"properties": map[string]interface{}{
				"id": id, "name": name, "address": addr, "description": desc,
				"cover_image": cover, "available_units": avail, "units": units,
			},
		})
	}
	writeJSON(w, 200, map[string]interface{}{"type": "FeatureCollection", "features": features})
}

// ---------- catalog ----------
func catalogHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	// reuse leaflet data but simpler: areas + units
	rows, _ := db.Query(context.Background(), `SELECT id::text, name, COALESCE(address,''), COALESCE(description,''), COALESCE(cover_image,''), center_lat, center_lng, geojson FROM house.house_areas WHERE active=TRUE`)
	defer rows.Close()
	areas := []map[string]interface{}{}
	for rows.Next() {
		var id, name, addr, desc, cover string
		var lat, lng *float64
		var geojson []byte
		rows.Scan(&id, &name, &addr, &desc, &cover, &lat, &lng, &geojson)
		urows, _ := db.Query(context.Background(), `SELECT id::text, area_id::text, COALESCE(code,''), name, COALESCE(type_name,''), land_area, building_area, bedrooms, bathrooms, price, floor_plan_img, gallery_imgs, state FROM house.house_units WHERE area_id=$1 AND active=TRUE`, id)
		units := []map[string]interface{}{}
		for urows.Next() {
			var uid, aid, code, uname, tname string
			var land, build *float64
			var bed, bath *int
			var price float64
			var fp *string
			var gallery []byte
			var state string
			urows.Scan(&uid, &aid, &code, &uname, &tname, &land, &build, &bed, &bath, &price, &fp, &gallery, &state)
			g := []interface{}{}
			if gallery != nil {
				json.Unmarshal(gallery, &g)
			}
			units = append(units, map[string]interface{}{
				"id": uid, "area_id": aid, "code": code, "name": uname, "type_name": tname,
				"land_area": land, "building_area": build, "bedrooms": bed, "bathrooms": bath,
				"price": price, "floor_plan_img": fp, "gallery_imgs": g, "state": state,
			})
		}
		urows.Close()
		areas = append(areas, map[string]interface{}{
			"id": id, "name": name, "address": addr, "description": desc, "cover_image": cover,
			"center_lat": lat, "center_lng": lng, "geojson": json.RawMessage(geojson), "units": units,
		})
	}
	writeJSON(w, 200, map[string]interface{}{"areas": areas, "server_time": time.Now().UTC().Format(time.RFC3339)})
}

// ---------- sales transactions list ----------
func salesTransactionsHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	salesID := r.URL.Query().Get("sales_id")
	if salesID == "" {
		salesID = u.ID
	}
	if u.Role == "sales" {
		salesID = u.ID
	}
	rows, err := db.Query(context.Background(), `SELECT t.id::text, t.client_uuid::text, t.area_id::text, t.unit_id::text, COALESCE(c.name,''), t.transaction_date, t.agreed_price, t.dp_amount, t.dp_proof_url, t.status, t.synced_at FROM house.house_transactions t LEFT JOIN house.house_customers c ON c.id=t.customer_id WHERE t.sales_id=$1 ORDER BY t.transaction_date DESC`, salesID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var id, cu, area, unit, cname string
		var tdate time.Time
		var agreed, dp float64
		var proof *string
		var status string
		var synced *time.Time
		rows.Scan(&id, &cu, &area, &unit, &cname, &tdate, &agreed, &dp, &proof, &status, &synced)
		out = append(out, map[string]interface{}{
			"id": id, "client_uuid": cu, "area_id": area, "unit_id": unit, "customer_name": cname,
			"transaction_date": tdate, "agreed_price": agreed, "dp_amount": dp, "dp_proof_url": proof,
			"status": status, "synced_at": synced,
		})
	}
	writeJSON(w, 200, map[string]interface{}{"transactions": out})
}

// ---------- create transaction ----------
type txPayload struct {
	ClientUUID   string  `json:"client_uuid"`
	AreaID       string  `json:"area_id"`
	UnitID       string  `json:"unit_id"`
	CustomerName string  `json:"customer_name"`
	CustomerNIK  string  `json:"customer_nik"`
	CustomerPhone string `json:"customer_phone"`
	CustomerEmail string `json:"customer_email"`
	CustomerAddr  string `json:"customer_address"`
	AgreedPrice  float64 `json:"agreed_price"`
	DPAmount     float64 `json:"dp_amount"`
	DPProofURL   string  `json:"dp_proof_url"`
}

func createTransaction(w http.ResponseWriter, r *http.Request, db *pgxpool.Pool, payload txPayload, salesID string) (map[string]interface{}, error) {
	// validate client_uuid
	if payload.ClientUUID == "" {
		return nil, fmt.Errorf("client_uuid required")
	}
	// idempotency check
	var existing string
	err := db.QueryRow(context.Background(), `SELECT id::text FROM house.house_transactions WHERE client_uuid=$1`, payload.ClientUUID).Scan(&existing)
	if err == nil {
		return map[string]interface{}{"id": existing, "status": "duplicate"}, nil
	}
	// create customer
	var customerID string
	err = db.QueryRow(context.Background(), `INSERT INTO house.house_customers (name, nik, phone, email, address, create_uid, write_uid) VALUES ($1,$2,$3,$4,$5,$6,$6) RETURNING id::text`, payload.CustomerName, nullStr(payload.CustomerNIK), nullStr(payload.CustomerPhone), nullStr(payload.CustomerEmail), nullStr(payload.CustomerAddr), salesID).Scan(&customerID)
	if err != nil {
		return nil, err
	}
	// transaction
	tx, err := db.Begin(context.Background())
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	var txID string
	err = tx.QueryRow(context.Background(), `INSERT INTO house.house_transactions (client_uuid, area_id, unit_id, customer_id, sales_id, agreed_price, dp_amount, dp_proof_url, status, synced_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'dp_submitted', now()) RETURNING id::text`,
		payload.ClientUUID, nullUUID(payload.AreaID), payload.UnitID, customerID, salesID, payload.AgreedPrice, payload.DPAmount, nullStr(payload.DPProofURL)).Scan(&txID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(context.Background()); err != nil {
		return nil, err
	}
	return map[string]interface{}{"id": txID, "status": "synced"}, nil
}

func nullStr(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}
func nullUUID(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func postTransactionHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var payload txPayload
	if err := readJSON(r, &payload); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	res, err := createTransaction(w, r, db, payload, u.ID)
	_ = w
	if err != nil {
		// detect conflict
		msg := err.Error()
		if strings.Contains(msg, "already booked") || strings.Contains(msg, "already sold") {
			writeJSON(w, 409, map[string]string{"error": msg, "client_uuid": payload.ClientUUID})
			return
		}
		writeJSON(w, 500, map[string]string{"error": msg})
		return
	}
	// if duplicate from idempotency
	writeJSON(w, 200, res)
}

// wrapper to avoid unused
func createTransactionX(w http.ResponseWriter, r *http.Request, db *pgxpool.Pool, payload txPayload, salesID string) (map[string]interface{}, error) {
	return createTransaction(w, r, db, payload, salesID)
}

func syncHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var body struct {
		Items []txPayload `json:"items"`
	}
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	synced := []string{}
	duplicates := []string{}
	conflicts := []map[string]string{}
	for _, it := range body.Items {
		res, err := createTransactionX(w, r, db, it, u.ID)
		if err != nil {
			msg := err.Error()
			if strings.Contains(msg, "already booked") || strings.Contains(msg, "already sold") {
				conflicts = append(conflicts, map[string]string{"client_uuid": it.ClientUUID, "reason": msg})
			} else {
				conflicts = append(conflicts, map[string]string{"client_uuid": it.ClientUUID, "reason": msg})
			}
			continue
		}
		if res["status"] == "duplicate" {
			duplicates = append(duplicates, it.ClientUUID)
		} else {
			synced = append(synced, it.ClientUUID)
		}
	}
	writeJSON(w, 200, map[string]interface{}{
		"synced": synced, "duplicates": duplicates, "conflicts": conflicts,
	})
}

// ---------- admin verify ----------
func verifyTransactionHandler(w http.ResponseWriter, r *http.Request) {
	// path /api/admin/transactions/:id/verify
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// expected: api admin transactions {id} verify
	if len(parts) < 5 {
		writeJSON(w, 400, map[string]string{"error": "bad path"})
		return
	}
	id := parts[3]
	var body struct {
		Action string `json:"action"` // approve or cancel
	}
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	status := "approved"
	if body.Action == "cancel" {
		status = "cancel"
	}
	if body.Action == "in_progress" {
		status = "in_progress"
	}
	if body.Action == "completed" {
		status = "completed"
	}
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	u := currentUser(r)
	_, err = db.Exec(context.Background(), `UPDATE house.house_transactions SET status=$1, write_uid=$2 WHERE id=$3`, status, u.ID, id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"id": id, "status": status})
}

// ---------- admin payments ----------
func paymentsHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	if r.Method == "GET" {
		rows, _ := db.Query(context.Background(), `SELECT id::text, transaction_id::text, payment_type, due_date, amount_due, amount_paid, paid_date, proof_url, status FROM house.house_payments ORDER BY due_date`)
		defer rows.Close()
		out := []map[string]interface{}{}
		for rows.Next() {
			var id, txid, ptype, status string
			var due, paid *time.Time
			var dueAmt, paidAmt float64
			var proof *string
			rows.Scan(&id, &txid, &ptype, &due, &dueAmt, &paidAmt, &paid, &proof, &status)
			out = append(out, map[string]interface{}{
				"id": id, "transaction_id": txid, "payment_type": ptype, "due_date": due,
				"amount_due": dueAmt, "amount_paid": paidAmt, "paid_date": paid, "proof_url": proof, "status": status,
			})
		}
		writeJSON(w, 200, map[string]interface{}{"payments": out})
		return
	}
	var body struct {
		TransactionID string  `json:"transaction_id"`
		PaymentType   string  `json:"payment_type"`
		DueDate       string  `json:"due_date"`
		AmountDue     float64 `json:"amount_due"`
		AmountPaid    float64 `json:"amount_paid"`
		PaidDate      string  `json:"paid_date"`
		ProofURL      string  `json:"proof_url"`
		Status        string  `json:"status"`
	}
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	status := body.Status
	if status == "" {
		status = "pending"
	}
	u := currentUser(r)
	var due interface{}
	if body.DueDate != "" {
		due = body.DueDate
	}
	var paid interface{}
	if body.PaidDate != "" {
		paid = body.PaidDate
	}
	var id string
	err = db.QueryRow(context.Background(), `INSERT INTO house.house_payments (transaction_id, payment_type, due_date, amount_due, amount_paid, paid_date, proof_url, status, create_uid, write_uid) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9) RETURNING id::text`,
		body.TransactionID, body.PaymentType, due, body.AmountDue, body.AmountPaid, paid, nullStr(body.ProofURL), status, u.ID).Scan(&id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"id": id})
}

// ---------- reports ----------
func reportsWeeklyHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	salesID := r.URL.Query().Get("sales_id")
	q := `SELECT week_start, iso_year, iso_week, sales_id::text, transaction_count, total_sales, total_dp FROM house.house_report_weekly`
	args := []interface{}{}
	if salesID != "" {
		q += ` WHERE sales_id=$1`
		args = append(args, salesID)
	}
	q += ` ORDER BY week_start DESC`
	rows, err := db.Query(context.Background(), q, args...)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var ws time.Time
		var iy, iw, cnt int
		var sid *string
		var ts, td float64
		rows.Scan(&ws, &iy, &iw, &sid, &cnt, &ts, &td)
		out = append(out, map[string]interface{}{
			"week_start": ws, "iso_year": iy, "iso_week": iw, "sales_id": sid,
			"transaction_count": cnt, "total_sales": ts, "total_dp": td,
		})
	}
	writeJSON(w, 200, map[string]interface{}{"rows": out})
}

func reportsMonthlyHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	salesID := r.URL.Query().Get("sales_id")
	q := `SELECT month_start, yr, mon, sales_id::text, transaction_count, total_sales, total_dp FROM house.house_report_monthly`
	args := []interface{}{}
	if salesID != "" {
		q += ` WHERE sales_id=$1`
		args = append(args, salesID)
	}
	q += ` ORDER BY month_start DESC`
	rows, err := db.Query(context.Background(), q, args...)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var ms time.Time
		var y, m, cnt int
		var sid *string
		var ts, td float64
		rows.Scan(&ms, &y, &m, &sid, &cnt, &ts, &td)
		out = append(out, map[string]interface{}{
			"month_start": ms, "year": y, "month": m, "sales_id": sid,
			"transaction_count": cnt, "total_sales": ts, "total_dp": td,
		})
	}
	writeJSON(w, 200, map[string]interface{}{"rows": out})
}

// ---------- admin master data: areas/units ----------
func adminAreasHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	if r.Method == "GET" {
		rows, _ := db.Query(context.Background(), `SELECT id::text, name, COALESCE(address,''), COALESCE(description,''), COALESCE(cover_image,''), center_lat, center_lng, geojson FROM house.house_areas ORDER BY sequence, name`)
		defer rows.Close()
		out := []map[string]interface{}{}
		for rows.Next() {
			var id, name, addr, desc, cover string
			var lat, lng *float64
			var geojson []byte
			rows.Scan(&id, &name, &addr, &desc, &cover, &lat, &lng, &geojson)
			out = append(out, map[string]interface{}{"id": id, "name": name, "address": addr, "description": desc, "cover_image": cover, "center_lat": lat, "center_lng": lng, "geojson": json.RawMessage(geojson)})
		}
		writeJSON(w, 200, map[string]interface{}{"areas": out})
		return
	}
	var body map[string]interface{}
	readJSON(r, &body)
	u := currentUser(r)
	if r.Method == "POST" {
		_, err := db.Exec(context.Background(), `INSERT INTO house.house_areas (name, address, description, cover_image, center_lat, center_lng, geojson, create_uid, write_uid) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)`,
			body["name"], body["address"], body["description"], body["cover_image"], body["center_lat"], body["center_lng"], body["geojson"], u.ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	if r.Method == "PUT" {
		id, _ := body["id"].(string)
		_, err := db.Exec(context.Background(), `UPDATE house.house_areas SET name=$1, address=$2, description=$3, cover_image=$4, center_lat=$5, center_lng=$6, geojson=$7, write_uid=$8 WHERE id=$9`,
			body["name"], body["address"], body["description"], body["cover_image"], body["center_lat"], body["center_lng"], body["geojson"], u.ID, id)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	writeJSON(w, 405, map[string]string{"error": "method not allowed"})
}

func adminUnitsHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	if r.Method == "GET" {
		areaID := r.URL.Query().Get("area_id")
		q := `SELECT id::text, area_id::text, COALESCE(code,''), name, COALESCE(type_name,''), land_area, building_area, bedrooms, bathrooms, price, floor_plan_img, gallery_imgs, state FROM house.house_units`
		args := []interface{}{}
		if areaID != "" {
			q += ` WHERE area_id=$1`
			args = append(args, areaID)
		}
		q += ` ORDER BY sequence, name`
		rows, _ := db.Query(context.Background(), q, args...)
		defer rows.Close()
		out := []map[string]interface{}{}
		for rows.Next() {
			var id, aid, code, name, tname string
			var land, build *float64
			var bed, bath *int
			var price float64
			var fp *string
			var gallery []byte
			var state string
			rows.Scan(&id, &aid, &code, &name, &tname, &land, &build, &bed, &bath, &price, &fp, &gallery, &state)
			g := []interface{}{}
			if gallery != nil {
				json.Unmarshal(gallery, &g)
			}
			out = append(out, map[string]interface{}{"id": id, "area_id": aid, "code": code, "name": name, "type_name": tname, "land_area": land, "building_area": build, "bedrooms": bed, "bathrooms": bath, "price": price, "floor_plan_img": fp, "gallery_imgs": g, "state": state})
		}
		writeJSON(w, 200, map[string]interface{}{"units": out})
		return
	}
	var body map[string]interface{}
	readJSON(r, &body)
	u := currentUser(r)
	if r.Method == "POST" {
		gal, _ := json.Marshal(body["gallery_imgs"])
		if body["gallery_imgs"] == nil {
			gal = []byte("[]")
		}
		_, err := db.Exec(context.Background(), `INSERT INTO house.house_units (area_id, code, name, type_name, land_area, building_area, bedrooms, bathrooms, price, floor_plan_img, gallery_imgs, state, create_uid, write_uid) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$13)`,
			body["area_id"], body["code"], body["name"], body["type_name"], body["land_area"], body["building_area"], body["bedrooms"], body["bathrooms"], body["price"], body["floor_plan_img"], string(gal), body["state"], u.ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	if r.Method == "PUT" {
		id, _ := body["id"].(string)
		gal, _ := json.Marshal(body["gallery_imgs"])
		if body["gallery_imgs"] == nil {
			gal = []byte("[]")
		}
		state := body["state"]
		if state == nil {
			state = "available"
		}
		_, err := db.Exec(context.Background(), `UPDATE house.house_units SET area_id=$1, code=$2, name=$3, type_name=$4, land_area=$5, building_area=$6, bedrooms=$7, bathrooms=$8, price=$9, floor_plan_img=$10, gallery_imgs=$11, state=$12, write_uid=$13 WHERE id=$14`,
			body["area_id"], body["code"], body["name"], body["type_name"], body["land_area"], body["building_area"], body["bedrooms"], body["bathrooms"], body["price"], body["floor_plan_img"], string(gal), state, u.ID, id)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	writeJSON(w, 405, map[string]string{"error": "method not allowed"})
}

// admin transactions list
func adminTransactionsHandler(w http.ResponseWriter, r *http.Request) {
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	rows, _ := db.Query(context.Background(), `SELECT t.id::text, t.client_uuid::text, t.unit_id::text, COALESCE(c.name,''), COALESCE(u.name,''), t.transaction_date, t.agreed_price, t.dp_amount, t.dp_proof_url, t.status FROM house.house_transactions t LEFT JOIN house.house_customers c ON c.id=t.customer_id LEFT JOIN house.house_users u ON u.id=t.sales_id ORDER BY t.transaction_date DESC`)
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var id, cu, unit, cname, sname string
		var tdate time.Time
		var agreed, dp float64
		var proof *string
		var status string
		rows.Scan(&id, &cu, &unit, &cname, &sname, &tdate, &agreed, &dp, &proof, &status)
		out = append(out, map[string]interface{}{"id": id, "client_uuid": cu, "unit_id": unit, "customer_name": cname, "sales_name": sname, "transaction_date": tdate, "agreed_price": agreed, "dp_amount": dp, "dp_proof_url": proof, "status": status})
	}
	writeJSON(w, 200, map[string]interface{}{"transactions": out})
}

// ---------- static ----------
func serveIndex(w http.ResponseWriter, r *http.Request) {
	// serve web files
	path := r.URL.Path
	if path == "/" {
		path = "/index.html"
	}
	name := "web" + path
	// if not found, try index.html
	f, err := webFS.Open(name)
	if err != nil {
		// SPA fallback not needed; try web/index.html
		f, err = webFS.Open("web/index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	defer f.Close()
	// content type
	if strings.HasSuffix(name, ".html") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	} else if strings.HasSuffix(name, ".css") {
		w.Header().Set("Content-Type", "text/css")
	} else if strings.HasSuffix(name, ".js") {
		w.Header().Set("Content-Type", "application/javascript")
	} else if strings.HasSuffix(name, ".json") {
		w.Header().Set("Content-Type", "application/json")
	} else if strings.HasSuffix(name, ".webmanifest") {
		w.Header().Set("Content-Type", "application/manifest+json")
	} else if strings.HasSuffix(name, ".webmanifest") {
		w.Header().Set("Content-Type", "application/manifest+json")
	}
	io.Copy(w, f)
}

// ---------- sales photos album ----------
func salesPhotosHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	db, err := getDB()
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "db unavailable"})
		return
	}
	if r.Method == "GET" {
		salesID := r.URL.Query().Get("sales_id")
		if salesID == "" { salesID = u.ID }
		rows, _ := db.Query(context.Background(), `SELECT id::text, sales_id::text, transaction_id::text, url, caption, create_date FROM house.house_photos WHERE sales_id=$1 ORDER BY create_date DESC`, salesID)
		defer rows.Close()
		out := []map[string]interface{}{}
		for rows.Next() {
			var id, sid string
			var tid *string
			var url, caption *string
			var cd time.Time
			rows.Scan(&id, &sid, &tid, &url, &caption, &cd)
			out = append(out, map[string]interface{}{"id": id, "sales_id": sid, "transaction_id": tid, "url": url, "caption": caption, "create_date": cd})
		}
		writeJSON(w, 200, map[string]interface{}{"photos": out})
		return
	}
	// POST multipart
	r.ParseMultipartForm(20 << 20)
	file, header, err := r.FormFile("photo")
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "photo required"})
		return
	}
	defer file.Close()
	os.MkdirAll("uploads", 0755)
	ext := filepath.Ext(header.Filename)
	name := fmt.Sprintf("%d%s", time.Now().UnixNano(), ext)
	dst, err := os.Create(filepath.Join("uploads", name))
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	defer dst.Close()
	io.Copy(dst, file)
	url := "/uploads/" + name
	txID := r.FormValue("transaction_id")
	caption := r.FormValue("caption")
	var tid interface{}
	if txID != "" { tid = txID }
	var id string
	err = db.QueryRow(context.Background(), `INSERT INTO house.house_photos (sales_id, transaction_id, url, caption) VALUES ($1,$2,$3,$4) RETURNING id::text`, u.ID, tid, url, nullStr(caption)).Scan(&id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"id": id, "url": url})
}

func main() {
	// load .env
	if f, err := os.Open(".env"); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				os.Setenv(parts[0], parts[1])
			}
		}
	}
	// re-read env after load
	port = envInt("PORT", 8080)
	dbURL = firstEnv("NEON_DATABASE_URL", "DATABASE_URL")
	secret = firstEnv("SESSION_SECRET", "dev-secret-change-me")

	initDB()
	if dbInitErr != nil {
		log.Printf("DB warning: %v", dbInitErr)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("OK")) })
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		db, err := getDB()
		if err != nil {
			writeJSON(w, 503, map[string]string{"status": "unavailable", "error": err.Error()})
			return
		}
		if err := db.Ping(context.Background()); err != nil {
			writeJSON(w, 503, map[string]string{"status": "unreachable", "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "connected"})
	})

	// auth
	mux.HandleFunc("/api/auth/login", loginHandler)
	mux.HandleFunc("/api/auth/guest", guestLoginHandler)

	// public
	mux.HandleFunc("/api/leaflet/areas", leafletAreasHandler)
	mux.HandleFunc("/api/sales/catalog", salesOrAdmin(catalogHandler))

	// sales
	mux.HandleFunc("/api/sales/transactions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			salesOrAdmin(postTransactionHandler)(w, r)
		} else {
			salesOrAdmin(salesTransactionsHandler)(w, r)
		}
	})
	mux.HandleFunc("/api/sales/sync", salesOrAdmin(syncHandler))
	mux.HandleFunc("/api/sales/photos", salesOrAdmin(salesPhotosHandler))

	// admin
	mux.HandleFunc("/api/admin/transactions", adminOnly(adminTransactionsHandler))
	mux.HandleFunc("/api/admin/transactions/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/verify") {
			adminOnly(verifyTransactionHandler)(w, r)
		} else {
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/api/admin/payments", adminOnly(paymentsHandler))
	mux.HandleFunc("/api/admin/reports/weekly", adminOnly(reportsWeeklyHandler))
	mux.HandleFunc("/api/admin/reports/monthly", adminOnly(reportsMonthlyHandler))
	mux.HandleFunc("/api/admin/areas", adminOnly(adminAreasHandler))
	mux.HandleFunc("/api/admin/units", adminOnly(adminUnitsHandler))

	// uploads
	os.MkdirAll("uploads", 0755)
	mux.Handle("/uploads/", http.StripPrefix("/uploads/", http.FileServer(http.Dir("uploads"))))

	// static (catch-all)
	mux.HandleFunc("/", serveIndex)

	addr := fmt.Sprintf("0.0.0.0:%d", port)
	log.Printf("Perumahan server starting on %s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatal(err)
	}
}
