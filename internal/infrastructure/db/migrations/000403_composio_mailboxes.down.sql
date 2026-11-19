-- Preserve imported mailbox links and the accepted vendor value on rollback;
-- v0.8.9 ignores unknown vendors safely. Only the new uniqueness rule is removed.
DROP INDEX IF EXISTS public.idx_email_accounts_vendor_mailbox;
DROP INDEX IF EXISTS public.idx_vendor_connections_one_composio;
