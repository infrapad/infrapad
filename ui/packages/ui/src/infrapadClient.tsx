import { createContext, type ReactNode, useContext } from "react";
import {
  applyAnnotationPatch,
  getDocument,
  listBlockHistory,
  listDocuments,
  removeAnnotation,
  removeLogicalAnnotation,
  type AnnotationSegmentRef,
  type InfraPadFetch,
  type InfraPadServices,
} from "./api.js";

// Internal, per-mount binding of the host's destinations and request function.
// Keep the plain API helpers responsible for URLs, parsing and errors.
export function createInfrapadClient(services: InfraPadServices, hostFetch?: InfraPadFetch) {
  const { infrapadApiBaseUrl } = services;
  return {
    listDocuments: () => listDocuments(infrapadApiBaseUrl, hostFetch),
    getDocument: (docId: string) => getDocument(infrapadApiBaseUrl, docId, hostFetch),
    listBlockHistory: (docId: string, blockNumber: number) =>
      listBlockHistory(infrapadApiBaseUrl, docId, blockNumber, hostFetch),
    applyAnnotationPatch: (docId: string, patch: { removals: AnnotationSegmentRef[]; additions: AnnotationSegmentRef[] }) =>
      applyAnnotationPatch(infrapadApiBaseUrl, docId, patch, hostFetch),
    removeAnnotation: (docId: string, segment: AnnotationSegmentRef) =>
      removeAnnotation(infrapadApiBaseUrl, docId, segment, hostFetch),
    removeLogicalAnnotation: (docId: string, annotationId: string) =>
      removeLogicalAnnotation(infrapadApiBaseUrl, docId, annotationId, hostFetch),
  };
}

export type InfrapadClient = ReturnType<typeof createInfrapadClient>;

const InfrapadClientContext = createContext<InfrapadClient | null>(null);

export function InfrapadClientProvider({ client, children }: { client: InfrapadClient; children: ReactNode }) {
  return <InfrapadClientContext.Provider value={client}>{children}</InfrapadClientContext.Provider>;
}

export function useInfrapadClient(): InfrapadClient {
  const client = useContext(InfrapadClientContext);
  if (!client) throw new Error("InfraPad request client requires InfraPadDocuments");
  return client;
}
