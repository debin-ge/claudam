/** "写信到 …", or, where no address is set, whom to turn to. */
export function WriteToUs({ contact }: { contact: string | null }) {
  if (contact === null) return "联系管理员";
  return (
    <>
      写信到{" "}
      <a href={`mailto:${contact}`} className="underline underline-offset-4">
        {contact}
      </a>
    </>
  );
}
