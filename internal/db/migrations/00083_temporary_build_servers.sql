-- Temporary build servers (ADR 0122): one Servera ordered itself. It takes part in the private network
-- for as long as it exists, and in nothing else.

-- +goose Up
ALTER TABLE nodes ADD COLUMN temporary boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE nodes DROP COLUMN temporary;
