// Pages that only say something.
import { SearchXIcon, type LucideIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Link } from "react-router";
import { PageHeader } from "../components/page";
import { buttonVariants } from "../components/ui/button";
import { Card } from "../components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "../components/ui/empty";

export function Say({ icon: Icon, title, text, children }: { icon: LucideIcon; title: string; text: ReactNode; children?: ReactNode }) {
  return (
    <Card>
      <Empty>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <Icon />
          </EmptyMedia>
          <EmptyTitle>{title}</EmptyTitle>
          <EmptyDescription>{text}</EmptyDescription>
        </EmptyHeader>
        {children}
      </Empty>
    </Card>
  );
}

export function NotFoundPage({ what, to, action }: { what: string; to: string; action: string }) {
  return (
    <>
      <PageHeader title={what} />
      <Say icon={SearchXIcon} title="这里什么都没有" text="可能是网址不对，也可能已经删掉了。">
        <Link to={to} className={buttonVariants({ variant: "outline" })}>
          {action}
        </Link>
      </Say>
    </>
  );
}
