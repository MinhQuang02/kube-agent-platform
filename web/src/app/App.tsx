import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState } from "react";
import { RouterProvider, createBrowserRouter } from "react-router";
import { ApiError } from "@/api/client";
import { AuthGate } from "./auth";
import { NamespaceProvider } from "./namespace";
import { routes } from "./routes";

export function newQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        // Authorization and validation errors do not go away on retry.
        retry: (failures, error) => !(error instanceof ApiError && error.status < 500) && failures < 2,
        refetchOnWindowFocus: true,
      },
    },
  });
}

export function App() {
  const [client] = useState(newQueryClient);
  const [router] = useState(() => createBrowserRouter(routes));
  return (
    <QueryClientProvider client={client}>
      <NamespaceProvider>
        <AuthGate>
          <RouterProvider router={router} />
        </AuthGate>
      </NamespaceProvider>
    </QueryClientProvider>
  );
}
