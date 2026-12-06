-- A provider's sealed header values, as JSON of header name to sealed value. Kept apart from
-- secret so that a version without headers still reads secret as the sealed API key.
ALTER TABLE config_items ADD COLUMN secret_headers TEXT NOT NULL DEFAULT '';
