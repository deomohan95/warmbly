import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import VendorAccountStep from "./VendorAccountStep";

vi.mock("@/hooks/context/confirm", () => ({ useConfirm: () => ({ show: vi.fn() }) }));
vi.mock("@/lib/api/hooks/app/emails/useMailboxGrants", () => ({ useGrantConfig: () => ({ data: {} }) }));
vi.mock("@/lib/api/hooks/app/emails/useMailboxVendors", () => ({
    useCreateVendorConnection: () => ({ isPending: false, mutateAsync: vi.fn() }),
    useDeleteVendorConnection: () => ({ mutateAsync: vi.fn() }),
    useStartVendorReconnect: () => ({ mutateAsync: vi.fn() }),
    useUpdateVendorConnection: () => ({ isPending: false, mutateAsync: vi.fn() }),
    useVendorReconnect: () => ({ data: undefined }),
}));

afterEach(cleanup);

it("opens the one-key Composio warmup flow directly", () => {
    const { container } = render(
        <VendorAccountStep
            initialVendorId="composio"
            catalog={[{
                id: "composio",
                label: "Composio",
                website: "https://composio.dev",
                key_help_url: "https://app.composio.dev/settings",
                fields: [{ key: "api_key", label: "API key", secret: true, required: true }],
            }]}
            connections={[]}
            loading={false}
            selectedId={null}
            onSelect={vi.fn()}
            onDirtyChange={vi.fn()}
        />,
    );

    expect(screen.getAllByText("Connect Composio")).toHaveLength(2);
    expect(container.querySelectorAll('input[type="password"]')).toHaveLength(1);
    expect(screen.getByText(/warmup partners only/i)).toBeInTheDocument();
    expect(screen.getByText(/5.*10/i)).toBeInTheDocument();
    expect(container.querySelector('img[src="/logos/vendors/composio.svg"]')).toBeInTheDocument();
});
