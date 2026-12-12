ALTER TABLE dns_zones ADD COLUMN dnssec TEXT NOT NULL DEFAULT ''; -- '' | on | insecure (signatures being withdrawn)
