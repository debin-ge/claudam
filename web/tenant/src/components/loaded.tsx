// A page while its data is on the way, when it does not come, and when what
// is shown is from before (12 §8.3).
import type { ReactNode } from "react";
import { CircleAlertIcon, CloudOffIcon } from "lucide-react";
import type { UseQueryResult } from "@tanstack/react-query";
import { explain } from "../lib/errors";
import { Time } from "./page";
import { Alert, AlertDescription, AlertTitle } from "./ui/alert";
import { Button } from "./ui/button";
import { Spinner } from "./ui/spinner";

export function Loading() {
  return (
    <div className="grid place-items-center py-24 text-muted-foreground">
      <Spinner aria-label="正在读取" className="size-6" />
    </div>
  );
}

export function Failed({ error, retry }: { error: unknown; retry: () => void }) {
  return (
    <div className="mx-auto w-full max-w-md space-y-4 py-16">
      <Alert variant="danger">
        <CircleAlertIcon />
        <AlertTitle>读取不到</AlertTitle>
        <AlertDescription>{explain(error)}</AlertDescription>
      </Alert>
      <Button variant="outline" onClick={retry}>
        重试
      </Button>
    </div>
  );
}

type Query<T> = Pick<UseQueryResult<T>, "data" | "error" | "isError" | "dataUpdatedAt" | "refetch">;

export function Loaded<T>({ query, children }: { query: Query<T>; children: (data: T) => ReactNode }) {
  if (query.data === undefined) return query.isError ? <Failed error={query.error} retry={() => void query.refetch()} /> : <Loading />;
  return (
    <>
      {query.isError && (
        <Alert variant="warning">
          <CloudOffIcon />
          <AlertTitle>没更新到</AlertTitle>
          <AlertDescription>
            <p>
              下面是 <Time at={new Date(query.dataUpdatedAt).toISOString()} /> 的内容。连上以后会自己更新。
            </p>
          </AlertDescription>
        </Alert>
      )}
      {children(query.data)}
    </>
  );
}
