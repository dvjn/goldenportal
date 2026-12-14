import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import { type RenderOptions, render } from "@testing-library/react";
import type { ReactElement, ReactNode } from "react";
import { ThemeProvider } from "@/components/theme-provider";
import { createAppRouter } from "@/router";
import { createTestQueryClient } from "./query-client";

export { createTestQueryClient };

export function renderWithQueryClient(
  ui: ReactElement,
  queryClient = createTestQueryClient(),
  options?: Omit<RenderOptions, "wrapper">,
) {
  // biome-ignore lint/correctness/noComponentHookFactories: Testing Library keeps one wrapper per render, rerenders included.
  function Wrapper({ children }: Readonly<{ children: ReactNode }>) {
    return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
  }
  return { queryClient, ...render(ui, { wrapper: Wrapper, ...options }) };
}

export function renderRoute(path: string, queryClient = createTestQueryClient()) {
  const router = createAppRouter(queryClient, createMemoryHistory({ initialEntries: [path] }));
  const result = renderWithQueryClient(
    <ThemeProvider>
      <RouterProvider router={router} />
    </ThemeProvider>,
    queryClient,
  );
  return { router, ...result };
}
