-- SPDX-License-Identifier: AGPL-3.0-only
-- Completed sign-ins (and first-run setup) per account and time: a sign-in
-- from a network the account did not sign in from recently is announced
-- (audit.SignInAddresses), which looks them up at every sign-in.
CREATE INDEX audit_log_signins ON audit_log(user_id, ts)
    WHERE action IN ('auth.setup', 'auth.login', 'auth.login_mfa') AND result = 'ok';
