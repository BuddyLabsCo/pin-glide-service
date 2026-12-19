-- Masked databases keep model issuance disabled.
SECURITY LABEL FOR anon ON COLUMN pin_glide.model_configurations.enabled
IS 'MASKED WITH VALUE false';

SECURITY LABEL FOR anon ON COLUMN pin_glide.model_configurations.workspace_id
IS 'MASKED WITH VALUE $$local-workspace$$';
