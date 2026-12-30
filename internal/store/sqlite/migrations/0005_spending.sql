-- What each client spent, per day (YYYY-MM-DD in limits.time_zone) and currency, and how many of its calls had a cost
-- aigw doesn't know. Each instance (store.live.instance) writes rows of its own; a client's spending is their sum. A day
-- is deleted once no daily, weekly or monthly window can count it.
CREATE TABLE client_spending (
	instance TEXT NOT NULL,
	client TEXT NOT NULL,
	day TEXT NOT NULL,
	currency TEXT NOT NULL,
	amount DOUBLE PRECISION NOT NULL,
	uncounted BIGINT NOT NULL,
	PRIMARY KEY (instance, client, day, currency)
);
CREATE INDEX client_spending_by_day ON client_spending (day);

-- The spending limits of a client made in the web UI, as JSON: amounts by currency, by window. NULL is no limit, as
-- clients kept before this migration have.
ALTER TABLE clients ADD COLUMN spending_limits TEXT;
