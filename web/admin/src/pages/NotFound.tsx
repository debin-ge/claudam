// A path the app does not know (11 §5).
import { FileQuestionIcon } from "lucide-react";
import { Link } from "react-router";
import { buttonVariants } from "../components/ui/button";
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "../components/ui/empty";

export function NotFound() {
  return (
    <Empty className="border bg-card">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <FileQuestionIcon />
        </EmptyMedia>
        <EmptyTitle>
          <h1 className="text-lg font-semibold">没有这一页</h1>
        </EmptyTitle>
        <EmptyDescription>地址不对，或者这一页已经不在了。从左边的导航进去。</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link to="/" className={buttonVariants({ variant: "outline", size: "sm" })}>
          回到总览
        </Link>
      </EmptyContent>
    </Empty>
  );
}
