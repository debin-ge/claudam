import { MegaphoneIcon } from "lucide-react";
import type { Activity, Announcement } from "../api/types";
import { PageHeader, Section, Time } from "../components/page";
import { Card } from "../components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "../components/ui/empty";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";

export function AnnouncementsPage({ items }: { items: Announcement[] }) {
  return (
    <>
      <PageHeader title="公告" />
      {items.length === 0 ? (
        <Card>
          <Empty>
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <MegaphoneIcon />
              </EmptyMedia>
              <EmptyTitle>还没有公告</EmptyTitle>
              <EmptyDescription>维护、停机这些事会写在这里。</EmptyDescription>
            </EmptyHeader>
          </Empty>
        </Card>
      ) : (
        items.map((a) => (
          <Section key={a.id} title={a.title} description={<Time at={a.publishedAt} />}>
            <p className="leading-relaxed whitespace-pre-wrap">{a.body}</p>
          </Section>
        ))
      )}
    </>
  );
}

export function ActivityPage({ items }: { items: Activity[] }) {
  return (
    <>
      <PageHeader title="操作记录" description="你的账号做过的事，最近 100 条。有不是你做的，马上改密码。" />
      <Card className="py-0">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="pl-4 sm:pl-6">时间</TableHead>
              <TableHead>做了什么</TableHead>
              <TableHead className="pr-4 max-sm:hidden sm:pr-6">来源地址</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((a) => (
              <TableRow key={a.id}>
                <TableCell className="pl-4 text-muted-foreground sm:pl-6">
                  <Time at={a.at} />
                </TableCell>
                <TableCell className="whitespace-normal">{a.text}</TableCell>
                <TableCell className="pr-4 font-mono text-xs text-muted-foreground max-sm:hidden sm:pr-6">{a.address}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </Card>
    </>
  );
}
