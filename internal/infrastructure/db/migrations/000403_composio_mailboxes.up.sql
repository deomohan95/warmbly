ALTER TABLE public.mailbox_vendor_connections
    DROP CONSTRAINT mailbox_vendor_connections_vendor_check;

ALTER TABLE public.mailbox_vendor_connections
    ADD CONSTRAINT mailbox_vendor_connections_vendor_check CHECK (vendor IN (
        'inboxkit', 'zapmail', 'mailforge', 'infraforge', 'maildoso', 'cheapinboxes', 'scaledmail', 'composio'
    ));

CREATE UNIQUE INDEX idx_email_accounts_vendor_mailbox
    ON public.email_accounts (vendor_connection_id, vendor_mailbox_id)
    WHERE vendor_connection_id IS NOT NULL AND vendor_mailbox_id <> '';

CREATE UNIQUE INDEX idx_vendor_connections_one_composio
    ON public.mailbox_vendor_connections (organization_id)
    WHERE vendor = 'composio';
