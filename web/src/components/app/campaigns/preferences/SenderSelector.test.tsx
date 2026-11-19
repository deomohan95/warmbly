import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import SenderSelector from "./SenderSelector";

const fixture = vi.hoisted(() => ({
    emails: [
        { id: "send", email: "send@example.test", name: "Send", provider: "gmail", status: "active", campaign_limit: 30 },
        { id: "warm", email: "warm@example.test", name: "Warm", provider: "gmail", status: "active", campaign_limit: 0 },
    ],
}));

vi.mock("@/hooks/context/user", () => ({ useUserProfile: () => ({ user: { tags: [] } }) }));
vi.mock("@/lib/api/hooks/app/emails/useEmails", () => ({ default: () => ({ emails: fixture.emails, isLoading: false }) }));

afterEach(cleanup);

it("does not offer warmup-only mailboxes as campaign senders", () => {
    render(<SenderSelector selectedTags={[]} onTagsChange={vi.fn()} selectedAccounts={[]} onAccountsChange={vi.fn()} />);
    fireEvent.click(screen.getByText(/All active mailboxes/));
    expect(screen.getByText("send@example.test")).toBeInTheDocument();
    expect(screen.queryByText("warm@example.test")).not.toBeInTheDocument();
});
