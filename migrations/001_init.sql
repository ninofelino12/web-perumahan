-- Perumahan schema
CREATE SCHEMA IF NOT EXISTS house;

-- users
CREATE TABLE IF NOT EXISTS house.house_users (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('admin','sales')),
  name TEXT NOT NULL,
  active BOOLEAN NOT NULL DEFAULT TRUE,
  create_uid UUID,
  create_date TIMESTAMPTZ NOT NULL DEFAULT now(),
  write_uid UUID,
  write_date TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- areas
CREATE TABLE IF NOT EXISTS house.house_areas (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  name TEXT NOT NULL,
  address TEXT,
  description TEXT,
  cover_image TEXT,
  center_lat DOUBLE PRECISION,
  center_lng DOUBLE PRECISION,
  geojson JSONB,
  available_units INT NOT NULL DEFAULT 0,
  active BOOLEAN NOT NULL DEFAULT TRUE,
  sequence INT NOT NULL DEFAULT 10,
  create_uid UUID,
  create_date TIMESTAMPTZ NOT NULL DEFAULT now(),
  write_uid UUID,
  write_date TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- units
CREATE TABLE IF NOT EXISTS house.house_units (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  area_id UUID NOT NULL REFERENCES house.house_areas(id) ON DELETE CASCADE,
  code TEXT,
  name TEXT NOT NULL,
  type_name TEXT,
  land_area NUMERIC,
  building_area NUMERIC,
  bedrooms INT,
  bathrooms INT,
  price NUMERIC NOT NULL DEFAULT 0,
  floor_plan_img TEXT,
  gallery_imgs JSONB DEFAULT '[]'::jsonb,
  state TEXT NOT NULL DEFAULT 'available' CHECK (state IN ('available','booked','sold')),
  active BOOLEAN NOT NULL DEFAULT TRUE,
  sequence INT NOT NULL DEFAULT 10,
  create_uid UUID,
  create_date TIMESTAMPTZ NOT NULL DEFAULT now(),
  write_uid UUID,
  write_date TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- customers
CREATE TABLE IF NOT EXISTS house.house_customers (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  name TEXT NOT NULL,
  nik TEXT,
  phone TEXT,
  email TEXT,
  address TEXT,
  active BOOLEAN NOT NULL DEFAULT TRUE,
  create_uid UUID,
  create_date TIMESTAMPTZ NOT NULL DEFAULT now(),
  write_uid UUID,
  write_date TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- transactions
CREATE TABLE IF NOT EXISTS house.house_transactions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  client_uuid UUID NOT NULL UNIQUE,
  area_id UUID REFERENCES house.house_areas(id),
  unit_id UUID NOT NULL REFERENCES house.house_units(id),
  customer_id UUID REFERENCES house.house_customers(id),
  sales_id UUID REFERENCES house.house_users(id),
  transaction_date TIMESTAMPTZ NOT NULL DEFAULT now(),
  agreed_price NUMERIC NOT NULL DEFAULT 0,
  dp_amount NUMERIC NOT NULL DEFAULT 0,
  dp_proof_url TEXT,
  status TEXT NOT NULL DEFAULT 'dp_submitted' CHECK (status IN ('dp_submitted','approved','in_progress','completed','cancel')),
  synced_at TIMESTAMPTZ,
  create_uid UUID,
  create_date TIMESTAMPTZ NOT NULL DEFAULT now(),
  write_uid UUID,
  write_date TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- payments
CREATE TABLE IF NOT EXISTS house.house_payments (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  transaction_id UUID NOT NULL REFERENCES house.house_transactions(id) ON DELETE CASCADE,
  payment_type TEXT NOT NULL DEFAULT 'installment',
  due_date DATE,
  amount_due NUMERIC NOT NULL DEFAULT 0,
  amount_paid NUMERIC NOT NULL DEFAULT 0,
  paid_date DATE,
  proof_url TEXT,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','partial','paid','overdue','cancel')),
  create_uid UUID,
  create_date TIMESTAMPTZ NOT NULL DEFAULT now(),
  write_uid UUID,
  write_date TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- indexes
CREATE INDEX IF NOT EXISTS idx_house_units_area_state ON house.house_units(area_id, state);
CREATE INDEX IF NOT EXISTS idx_house_transactions_date_state ON house.house_transactions(transaction_date, status);
CREATE INDEX IF NOT EXISTS idx_house_transactions_sales_date ON house.house_transactions(sales_id, transaction_date);
CREATE INDEX IF NOT EXISTS idx_house_payments_tx_due ON house.house_payments(transaction_id, due_date, status);
CREATE INDEX IF NOT EXISTS idx_house_areas_geojson ON house.house_areas USING GIN (geojson);

-- trigger function write_date
CREATE OR REPLACE FUNCTION house.fn_house_set_write_date() RETURNS trigger AS $$
BEGIN
  NEW.write_date := now();
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DO $$
DECLARE t text;
BEGIN
  FOR t IN SELECT unnest(ARRAY['house_users','house_areas','house_units','house_customers','house_transactions','house_payments']) LOOP
    EXECUTE format('DROP TRIGGER IF EXISTS trg_write_date ON house.%I', t);
    EXECUTE format('CREATE TRIGGER trg_write_date BEFORE UPDATE ON house.%I FOR EACH ROW EXECUTE FUNCTION house.fn_house_set_write_date()', t);
  END LOOP;
END $$;

-- trigger function sync unit state
CREATE OR REPLACE FUNCTION house.fn_house_sync_unit_state() RETURNS trigger AS $$
DECLARE
  v_active_count INT;
  v_completed_exists BOOLEAN;
BEGIN
  IF TG_OP = 'INSERT' OR (TG_OP = 'UPDATE' AND NEW.status IS DISTINCT FROM OLD.status) OR (TG_OP='UPDATE' AND NEW.unit_id IS DISTINCT FROM OLD.unit_id) THEN
    -- lock unit
    PERFORM 1 FROM house.house_units WHERE id = NEW.unit_id FOR UPDATE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'unit not found';
    END IF;

    IF NEW.status IN ('dp_submitted','approved','in_progress') THEN
      -- sold conflict
      IF EXISTS (SELECT 1 FROM house.house_units WHERE id = NEW.unit_id AND state = 'sold') THEN
        RAISE EXCEPTION 'unit already sold';
      END IF;
      SELECT count(*) INTO v_active_count FROM house.house_transactions
        WHERE unit_id = NEW.unit_id AND id <> NEW.id
        AND status IN ('dp_submitted','approved','in_progress');
      IF v_active_count > 0 THEN
        RAISE EXCEPTION 'unit already booked';
      END IF;
      UPDATE house.house_units SET state = 'booked', write_date = now() WHERE id = NEW.unit_id;
    ELSIF NEW.status = 'completed' THEN
      UPDATE house.house_units SET state = 'sold', write_date = now() WHERE id = NEW.unit_id;
    ELSIF NEW.status = 'cancel' THEN
      SELECT count(*) INTO v_active_count FROM house.house_transactions
        WHERE unit_id = NEW.unit_id AND id <> NEW.id
        AND status IN ('dp_submitted','approved','in_progress');
      IF v_active_count = 0 THEN
        SELECT EXISTS (SELECT 1 FROM house.house_transactions WHERE unit_id = NEW.unit_id AND status = 'completed') INTO v_completed_exists;
        IF NOT v_completed_exists THEN
          UPDATE house.house_units SET state = 'available', write_date = now() WHERE id = NEW.unit_id;
        END IF;
      END IF;
    END IF;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_sync_unit_state ON house.house_transactions;
CREATE TRIGGER trg_sync_unit_state BEFORE INSERT OR UPDATE ON house.house_transactions
  FOR EACH ROW EXECUTE FUNCTION house.fn_house_sync_unit_state();

-- views
CREATE OR REPLACE VIEW house.house_report_weekly AS
SELECT
  date_trunc('week', transaction_date)::date AS week_start,
  EXTRACT(isoyear FROM transaction_date)::int AS iso_year,
  EXTRACT(week FROM transaction_date)::int AS iso_week,
  sales_id,
  count(*)::int AS transaction_count,
  COALESCE(sum(agreed_price),0)::numeric AS total_sales,
  COALESCE(sum(dp_amount),0)::numeric AS total_dp
FROM house.house_transactions
WHERE status <> 'cancel'
GROUP BY date_trunc('week', transaction_date), EXTRACT(isoyear FROM transaction_date), EXTRACT(week FROM transaction_date), sales_id;

CREATE OR REPLACE VIEW house.house_report_monthly AS
SELECT
  date_trunc('month', transaction_date)::date AS month_start,
  EXTRACT(year FROM transaction_date)::int AS yr,
  EXTRACT(month FROM transaction_date)::int AS mon,
  sales_id,
  count(*)::int AS transaction_count,
  COALESCE(sum(agreed_price),0)::numeric AS total_sales,
  COALESCE(sum(dp_amount),0)::numeric AS total_dp
FROM house.house_transactions
WHERE status <> 'cancel'
GROUP BY date_trunc('month', transaction_date), EXTRACT(year FROM transaction_date), EXTRACT(month FROM transaction_date), sales_id;

-- seed users (passwords: admin123, sales123) stored as plain-ish hashed? We'll store sha256 hex for simplicity
INSERT INTO house.house_users (username, password_hash, role, name)
VALUES ('admin', '240be518fabd2724ddb6f04eeb1da5967448d7e831c08c8fa822809f74c720a9', 'admin', 'Admin Kantor')
ON CONFLICT (username) DO NOTHING;

INSERT INTO house.house_users (username, password_hash, role, name)
VALUES ('sales1', '6bc0a63cb29c92306020c0a6bbc358cc4628db277dc06e253535e126517ad637', 'sales', 'Sales Lapangan')
ON CONFLICT (username) DO NOTHING;

-- sample area + units
INSERT INTO house.house_areas (name, address, description, center_lat, center_lng, geojson, available_units)
VALUES ('Cluster Melati', 'Jl. Melati No.1', 'Cluster pertama', -6.2, 106.8,
  '{"type":"Polygon","coordinates":[[[106.79, -6.21],[106.81, -6.21],[106.81, -6.19],[106.79, -6.19],[106.79, -6.21]]]}'::jsonb, 0)
ON CONFLICT DO NOTHING;

-- sample units
INSERT INTO house.house_units (area_id, code, name, type_name, land_area, building_area, bedrooms, bathrooms, price, gallery_imgs, state)
SELECT a.id, 'M-01', 'Rumah Tipe 36', 'Tipe 36', 72, 36, 2, 1, 450000000, '["https://picsum.photos/seed/house1/400/300"]'::jsonb, 'available'
FROM house.house_areas a WHERE a.name='Cluster Melati'
ON CONFLICT DO NOTHING;

INSERT INTO house.house_units (area_id, code, name, type_name, land_area, building_area, bedrooms, bathrooms, price, gallery_imgs, state)
SELECT a.id, 'M-02', 'Rumah Tipe 45', 'Tipe 45', 90, 45, 3, 2, 650000000, '["https://picsum.photos/seed/house2/400/300"]'::jsonb, 'available'
FROM house.house_areas a WHERE a.name='Cluster Melati'
ON CONFLICT DO NOTHING;

INSERT INTO house.house_users (username, password_hash, role, name)
VALUES ('coba@com', '132e80d3caf4e1327ff9ad906aa5084ebdc5e625088b9133fcef2e38a58206cc', 'sales', 'Coba')
ON CONFLICT (username) DO NOTHING;

CREATE TABLE IF NOT EXISTS house.house_photos (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  sales_id UUID REFERENCES house.house_users(id),
  transaction_id UUID REFERENCES house.house_transactions(id),
  url TEXT NOT NULL,
  caption TEXT,
  create_date TIMESTAMPTZ NOT NULL DEFAULT now()
);
