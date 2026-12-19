INSERT INTO pin_glide.retention_policies
(schema_name, table_name, retention_days, date_column)
VALUES
('pin_glide', 'identity_auth_contexts', 7, 'expires_at')
ON CONFLICT (schema_name, table_name) DO UPDATE
    SET
        retention_days = EXCLUDED.retention_days,
        date_column = EXCLUDED.date_column;
