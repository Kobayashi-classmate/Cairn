-- SPDX-License-Identifier: AGPL-3.0-only
-- The security policies (security.require_2fa, security.token_idle_days).
--
-- mfa_required_since: when two-step sign-in became required of the account
-- (Unix seconds; 0 while it is not, or the account has it). Its grace
-- period counts from there (auth.SecondFactorPolicy).
ALTER TABLE users ADD COLUMN mfa_required_since INTEGER NOT NULL DEFAULT 0;
-- reenabled_at: when its owner took a token back into use after it had
-- gone unused for too long (Unix seconds; 0: never). Its idle time counts
-- from the latest of this, its last use and its creation.
ALTER TABLE api_tokens ADD COLUMN reenabled_at INTEGER NOT NULL DEFAULT 0;
