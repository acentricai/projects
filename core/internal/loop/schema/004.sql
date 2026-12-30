-- Why the provider does not accept the account, only with the problem
-- authentication_required. Empty if the login is to blame.
ALTER TABLE loops ADD COLUMN refusal TEXT NOT NULL DEFAULT '';
