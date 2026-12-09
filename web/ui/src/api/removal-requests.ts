import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiFetch } from "./client";

export type RemovalStatus = "pending" | "removed" | "dismissed";

/** Mirrors removalRequestBody in internal/api/v1/removal_requests.go. */
export interface RemovalRequest {
  id: string;
  path: string;
  size_bytes: number;
  reason: "duplicate_title" | "duplicate_identical" | "other";
  note?: string;
  /** The copy that is kept, when this file is a duplicate. */
  keep_path?: string;
  /** The app that marked it, such as "atlas". */
  requested_by?: string;
  status: RemovalStatus;
  /** Why the last attempt to remove it left it alone. */
  last_error?: string;
  created_at: string;
  resolved_at?: string;
  /** Set when Prism tracks the file. */
  movie_file_id?: string;
  movie_id?: string;
  movie_title?: string;
  /** It is the movie's one file. */
  only_file: boolean;
}

interface RemovalRequestList {
  items: RemovalRequest[];
  /** How many wait for a decision, whatever status was asked for. */
  pending: number;
}

export function useRemovalRequests(status: RemovalStatus = "pending") {
  return useQuery({
    queryKey: ["removal-requests", status],
    queryFn: () =>
      apiFetch<RemovalRequestList>(`/removal-requests?status=${status}`),
    // Another app adds to this list; look again now and then.
    refetchInterval: 60_000,
  });
}

/** Removes the file from disk. */
export function useApproveRemoval() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiFetch<RemovalRequest>(`/removal-requests/${id}/remove`, {
        method: "POST",
      }),
    // A refusal changes the request too (it records why), so refresh either way.
    onSettled: () => qc.invalidateQueries({ queryKey: ["removal-requests"] }),
  });
}

/** Closes the request and keeps the file. */
export function useDismissRemoval() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiFetch<RemovalRequest>(`/removal-requests/${id}/dismiss`, {
        method: "POST",
      }),
    onSettled: () => qc.invalidateQueries({ queryKey: ["removal-requests"] }),
  });
}
