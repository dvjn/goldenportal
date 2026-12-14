import { QueryClient, type QueryClientConfig } from "@tanstack/react-query";
import { queryDefaults } from "@/lib/query-defaults";

const queryClients = new Set<QueryClient>();

// createTestQueryClient never schedules garbage collection, since an infinite
// gcTime sets no timer, and clearQueryClients ends what it holds after each test.
export function createTestQueryClient(config?: Omit<QueryClientConfig, "defaultOptions">) {
  const queryClient = new QueryClient({
    ...config,
    defaultOptions: {
      queries: { ...queryDefaults.queries, gcTime: Infinity },
      mutations: { retry: false, gcTime: Infinity },
    },
  });
  queryClients.add(queryClient);
  return queryClient;
}

// clearQueryClients cancels every test query client's fetches and drops its
// queries and mutations, so no refetch or timer of a finished test runs on.
export function clearQueryClients() {
  for (const queryClient of queryClients) queryClient.clear();
  queryClients.clear();
}
