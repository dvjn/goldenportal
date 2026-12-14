import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { Blueprint, BlueprintSpec } from "@/features/blueprints";
import type { Impact } from "@/features/config-docs";
import { acmeConfig, ada, ok, stubApi } from "@/test/api";
import { renderRoute } from "@/test/render";

vi.mock("@/lib/api", async (importOriginal) => {
  const original = await importOriginal<typeof import("@/lib/api")>();
  return { ...original, api: original.createApi("http://localhost/api/web") };
});

afterEach(() => {
  vi.unstubAllGlobals();
});

const signedInBuilder = { "GET config": acmeConfig, "GET me": ok({ ...ada, role: "builder" }) };

const spec: BlueprintSpec = {
  identifier: "service",
  title: "Service",
  properties: [
    { identifier: "tier", title: "Tier", type: "string", required: true, enum: ["gold", "silver"] },
    { identifier: "owner", title: "Owner", type: "relation", relation: "team" },
    {
      identifier: "critical",
      title: "Critical",
      type: "boolean",
      compute: '.properties.tier == "gold"',
    },
  ],
};

const source = "identifier: service\ntitle: Service\n";

const service: Blueprint = {
  identifier: "service",
  title: "Service",
  published: {
    version: 1,
    source,
    spec,
    publishedAt: "2026-10-24T10:00:00Z",
    publishedBy: "ada@example.com",
  },
  draft: {
    source: `${source}description: Draft\n`,
    spec,
    issues: [],
    updatedAt: "2026-10-24T11:00:00Z",
    updatedBy: "ada@example.com",
  },
  createdAt: "2026-10-24T10:00:00Z",
};

const breakingImpact: Impact = {
  firstVersion: false,
  changes: [
    {
      section: "properties",
      identifier: "stars",
      change: "removed",
      breaking: true,
      detail: "removes it and the values entities have for it",
    },
  ],
  breaking: true,
  affected: 3,
  issues: [],
};

const serviceRoutes = {
  ...signedInBuilder,
  "GET blueprints/service": ok(service),
  "GET blueprints/service/versions": ok([
    { version: 1, publishedAt: "2026-10-24T10:00:00Z", publishedBy: "ada@example.com" },
  ]),
  "GET blueprints/service/usage": ok({
    entities: 12,
    sources: [],
    writers: [
      {
        connection: "registry",
        title: "Service Registry",
        entities: 12,
        mapped: true,
        lastRunAt: "2026-10-24T10:00:00Z",
      },
    ],
    references: [
      {
        blueprint: "deployment",
        title: "Deployment",
        property: "service",
        propertyTitle: "Service",
        many: false,
      },
    ],
  }),
};

describe("blueprints", () => {
  it("lists blueprints with their status and entities", async () => {
    stubApi({
      ...signedInBuilder,
      "GET catalog": ok([{ identifier: "service", title: "Service", entities: 51476 }]),
      "GET blueprints": ok([
        {
          identifier: "service",
          title: "Service",
          publishedVersion: 2,
          hasDraft: true,
          stats: { properties: 3, relations: 1 },
          updatedAt: "2026-10-24T10:00:00Z",
        },
      ]),
    });
    renderRoute("/blueprints");

    const row = (await screen.findByText("Service")).closest("tr") as HTMLElement;
    // Published, with a draft waiting.
    expect(within(row).getByText("Published")).toBeInTheDocument();
    expect(within(row).getByText("Draft")).toBeInTheDocument();
    expect(await within(row).findByRole("cell", { name: "51,476" })).toBeInTheDocument();
    // The primary action leads the page, not the table.
    expect(
      screen.getByRole("link", { name: "New Blueprint" }).closest("[data-slot=card]"),
    ).toBeNull();
  });

  it("keeps members out", async () => {
    stubApi({ "GET config": acmeConfig, "GET me": ok({ ...ada, role: "member" }) });
    const { router } = renderRoute("/blueprints");

    // They stay on the page, told why, with the navigation still there.
    expect(await screen.findByText("You don't have access to this page")).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/blueprints");
    expect(screen.getByRole("link", { name: "Home" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Blueprints" })).not.toBeInTheDocument();
  });

  it("shows the published blueprint read-only", async () => {
    stubApi(serviceRoutes);
    renderRoute("/blueprints/service");

    const tier = (await screen.findByText("Tier")).closest("tr") as HTMLElement;
    expect(within(tier).getByText("Required")).toBeInTheDocument();
    expect(within(tier).getByText("gold")).toBeInTheDocument();
    expect(within(tier).getByText("Stored")).toBeInTheDocument();
    const owner = screen.getByText("Owner").closest("tr") as HTMLElement;
    expect(within(owner).getByRole("link", { name: /team/ })).toHaveAttribute(
      "href",
      "/blueprints/team",
    );
    const critical = screen.getByText("Critical").closest("tr") as HTMLElement;
    expect(within(critical).getByText("Computed")).toBeInTheDocument();
    expect(await screen.findByText("There's an unpublished draft")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "View in Catalog" })).toHaveAttribute(
      "href",
      "/catalog/service",
    );
    const about = within(
      (await screen.findByText("About")).closest("[data-slot=card]") as HTMLElement,
    );
    expect(about.getByText("Entities").nextElementSibling).toHaveTextContent("12");
    expect(screen.getByRole("link", { name: "Service Registry" })).toHaveAttribute(
      "href",
      "/connections/registry",
    );
    expect(screen.getByText("updatedAt")).toBeInTheDocument();
    // Without retention, rows are kept for ever, which goes without saying.
    expect(about.queryByText("Retention")).toBeNull();
  });

  it("says how long rows are kept", async () => {
    const retained = {
      ...spec,
      retention: {
        by: "startedAt",
        keep: "30d",
        rules: [{ filter: { property: "tier", op: "eq", value: "gold" }, keep: "365d" }],
      },
    };
    stubApi({
      ...serviceRoutes,
      "GET blueprints/service": ok({
        ...service,
        published: service.published && { ...service.published, spec: retained },
      }),
    });
    renderRoute("/blueprints/service");

    const about = within(
      (await screen.findByText("About")).closest("[data-slot=card]") as HTMLElement,
    );
    expect(about.getByText("Retention").nextElementSibling).toHaveTextContent(
      "30d by startedAt, longer for 1 rule",
    );
  });

  it("leads the header with its trail, and shows the bar once it's scrolled past", async () => {
    const user = userEvent.setup();
    // jsdom can't scroll, so the test reports the header scrolling away.
    let scrolledPast: (past: boolean) => void = () => {};
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(callback: IntersectionObserverCallback) {
          scrolledPast = (past) =>
            callback(
              [
                {
                  isIntersecting: !past,
                  boundingClientRect: { top: past ? -200 : 80 },
                } as IntersectionObserverEntry,
              ],
              this as unknown as IntersectionObserver,
            );
        }
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    stubApi(serviceRoutes);
    const { router } = renderRoute("/blueprints/service");

    const heading = await screen.findByRole("heading", { level: 1, name: "Service" });
    expect(heading).toBeVisible();
    // At rest there's no bar; the trail is a row of the header, over its title.
    const bar = document.querySelector<HTMLElement>('[data-slot="page-bar"]') as HTMLElement;
    expect(bar).not.toBeVisible();
    const header = heading.closest<HTMLElement>('[data-slot="page-header"]') as HTMLElement;
    const crumbs = within(header).getByRole("navigation", { name: "breadcrumb" });
    expect(crumbs.compareDocumentPosition(heading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(crumbs).getByRole("link", { name: "Blueprints" })).toHaveAttribute(
      "href",
      "/blueprints",
    );
    // The header right below names the page, so the trail stops above it.
    expect(within(crumbs).queryByText("Service")).not.toBeInTheDocument();
    // A section's crumb leads with its tile, in gray.
    const section = within(crumbs).getByRole("link", { name: "Blueprints" }).parentElement;
    expect(section?.querySelector("span.size-6")).toHaveClass("bg-gray-500/15");
    expect(within(bar).queryByRole("tab")).not.toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Overview" })).toHaveAttribute("aria-selected", "true");

    // Scrolled past, the bar keeps the trail, still leading back up, beside
    // the tabs and actions, and the page's own tabs step aside.
    act(() => scrolledPast(true));
    expect(bar).toBeVisible();
    expect(bar).toHaveAttribute("data-collapsed");
    const compact = within(bar).getByRole("navigation", { name: "breadcrumb" });
    expect(within(compact).getByRole("link", { name: "Blueprints" })).toHaveAttribute(
      "href",
      "/blueprints",
    );
    // With the header gone, the trail ends in the page.
    expect(within(compact).getByRole("link", { name: "Service" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    // The trail's last crumb carries the page's icon, so the bar doesn't repeat it.
    expect(compact.parentElement?.querySelectorAll(":scope > span")).toHaveLength(0);
    expect(within(bar).getByRole("link", { name: "Export" })).toBeInTheDocument();
    expect(screen.getAllByRole("tab")).toHaveLength(4);
    await user.click(within(bar).getByRole("tab", { name: "Versions" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ tab: "versions" }));
    expect(within(bar).getByRole("tab", { name: "Versions" })).toHaveAttribute(
      "aria-selected",
      "true",
    );

    act(() => scrolledPast(false));
    expect(bar).not.toHaveAttribute("data-collapsed");
    expect(bar).not.toBeVisible();
    expect(within(bar).queryByRole("navigation", { name: "breadcrumb" })).not.toBeInTheDocument();
    expect(within(header).getByRole("navigation", { name: "breadcrumb" })).toBeInTheDocument();
    expect(within(bar).queryByRole("tab")).not.toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Versions" })).toHaveAttribute("aria-selected", "true");
  });

  it("lists its sources with how each connection last ran", async () => {
    const withSources: BlueprintSpec = {
      ...spec,
      sources: [
        {
          connection: "registry",
          resource: "services",
          mode: "upsert",
          filter: ".archived | not",
          entity: { identifier: ".id", properties: [{ identifier: "tier", expression: ".tier" }] },
        },
      ],
    };
    stubApi({
      ...serviceRoutes,
      "GET blueprints/service": ok({
        ...service,
        published: service.published && { ...service.published, spec: withSources },
        draft: undefined,
      }),
      "GET blueprints/service/usage": ok({
        entities: 12,
        sources: [
          {
            connection: "registry",
            title: "Service Registry",
            resource: "services",
            mode: "upsert",
            lastRunAt: "2026-10-24T10:00:00Z",
            lastRunOutcome: "warnings",
            empty: [],
          },
        ],
        writers: [],
        references: [],
      }),
    });
    renderRoute("/blueprints/service");

    const sources = within(
      (await screen.findByText("Sources")).closest("[data-slot=card]") as HTMLElement,
    );
    expect(await sources.findByRole("link", { name: "Service Registry" })).toHaveAttribute(
      "href",
      "/connections/registry",
    );
    expect(sources.getByText("services")).toBeInTheDocument();
    expect(sources.getByText("Upsert")).toBeInTheDocument();
    expect(sources.getByText("Last Run").nextElementSibling).toHaveTextContent(
      /registry had warnings/,
    );
    expect(sources.getByText("Filter").nextElementSibling).toHaveTextContent(".archived | not");
    // Fields are titled by the properties they fill.
    expect(sources.getByText("Tier").nextElementSibling).toHaveTextContent(".tier");
  });

  it("marks a source's expression that left a property empty on every entity", async () => {
    const withSources: BlueprintSpec = {
      ...spec,
      sources: [
        {
          connection: "registry",
          resource: "services",
          mode: "reconcile",
          entity: { identifier: ".id", properties: [{ identifier: "tier", expression: "._tier" }] },
        },
      ],
    };
    stubApi({
      ...serviceRoutes,
      "GET blueprints/service": ok({
        ...service,
        published: service.published && { ...service.published, spec: withSources },
        draft: undefined,
      }),
      "GET blueprints/service/usage": ok({
        entities: 12,
        sources: [
          {
            connection: "registry",
            title: "Service Registry",
            resource: "services",
            mode: "reconcile",
            lastRunAt: "2026-10-24T10:00:00Z",
            empty: [{ property: "tier", expression: "._tier" }],
          },
        ],
        writers: [],
        references: [],
      }),
    });
    renderRoute("/blueprints/service");

    const sources = within(
      (await screen.findByText("Sources")).closest("[data-slot=card]") as HTMLElement,
    );
    expect(await sources.findByText("Empty on Every Entity")).toBeInTheDocument();
    expect(sources.getByText("Tier").nextElementSibling).toHaveTextContent(
      "._tierEmpty on Every Entity",
    );
    expect(sources.getByText("Identifier").nextElementSibling).not.toHaveTextContent(
      "Empty on Every Entity",
    );
  });

  it("says when nothing writes it from a connection", async () => {
    stubApi(serviceRoutes);
    renderRoute("/blueprints/service");

    const sources = within(
      (await screen.findByText("Sources")).closest("[data-slot=card]") as HTMLElement,
    );
    expect(sources.getByText("No Sources")).toBeInTheDocument();
    expect(
      sources.getByText("Nothing writes service entities from a connection yet."),
    ).toBeInTheDocument();
  });

  it("labels source changes in the publish preview", async () => {
    const user = userEvent.setup();
    stubApi({
      ...serviceRoutes,
      "GET blueprints/service/draft/impact": ok({
        firstVersion: false,
        changes: [
          {
            section: "sources",
            identifier: "registry.services",
            change: "changed",
            breaking: false,
            detail:
              "changes how registry writes service from services; the next registry sync re-reads services",
          },
        ],
        breaking: false,
        affected: 0,
        issues: [],
      } satisfies Impact),
    });
    renderRoute("/blueprints/service?tab=definition");

    await user.click(await screen.findByRole("button", { name: "Publish" }));
    expect(await screen.findByText("Source")).toBeInTheDocument();
    expect(screen.getByText("registry.services")).toBeInTheDocument();
    expect(screen.getByText(/the next registry sync re-reads services/)).toBeInTheDocument();
  });

  it("edits the draft on the definition tab", async () => {
    stubApi(serviceRoutes);
    renderRoute("/blueprints/service?tab=definition");

    expect(await screen.findByRole("textbox", { name: "YAML" })).toHaveValue(service.draft?.source);
  });

  it("needs breaking changes acknowledged before publishing", async () => {
    const user = userEvent.setup();
    const requests = stubApi({
      ...serviceRoutes,
      "GET blueprints/service/draft/impact": ok(breakingImpact),
      "POST blueprints/service/draft/publish": ok({ version: 2 }),
    });
    renderRoute("/blueprints/service?tab=definition");

    await user.click(await screen.findByRole("button", { name: "Publish" }));
    const publish = await screen.findByRole("button", { name: "Publish Version" });
    expect(await screen.findByText("Breaking")).toBeInTheDocument();
    expect(publish).toBeDisabled();

    await user.click(screen.getByRole("checkbox"));
    await user.click(publish);

    expect(await screen.findByText("Published service version 2")).toBeInTheDocument();
    expect(await requests["POST blueprints/service/draft/publish"].json()).toEqual({
      acknowledgeBreaking: true,
    });
  });

  it("deletes only once the identifier is typed", async () => {
    const user = userEvent.setup();
    stubApi(serviceRoutes);
    renderRoute("/blueprints/service");

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const confirm = await screen.findByRole("button", { name: "Delete Blueprint" });
    expect(confirm).toBeDisabled();
    await user.type(screen.getByLabelText(/to confirm/), "service");
    expect(confirm).toBeEnabled();
  });
});
