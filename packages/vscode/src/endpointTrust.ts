const TRUSTED_ENDPOINTS_KEY = "hackl.trustedEndpoints.v1";

export interface EndpointTrustStore {
  get<T>(key: string): T | undefined;
  update(key: string, value: unknown): PromiseLike<void>;
}

// Endpoints arrive in the binary's normalized form, so equal ones match.
export function isEndpointTrusted(store: EndpointTrustStore | undefined, endpoint: string): boolean {
  return Boolean(store && endpoint && trustedEndpoints(store).includes(endpoint));
}

export async function trustEndpoint(store: EndpointTrustStore | undefined, endpoint: string): Promise<void> {
  if (!store || !endpoint) return;
  const trusted = new Set(trustedEndpoints(store));
  trusted.add(endpoint);
  await store.update(TRUSTED_ENDPOINTS_KEY, [...trusted].sort());
}

export async function clearTrustedEndpoints(store: EndpointTrustStore | undefined): Promise<void> {
  if (!store) return;
  await store.update(TRUSTED_ENDPOINTS_KEY, []);
}

function trustedEndpoints(store: EndpointTrustStore): string[] {
  const value = store.get<unknown>(TRUSTED_ENDPOINTS_KEY);
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];
}
