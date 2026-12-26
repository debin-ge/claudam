// Where to go after logging in: the page that wanted it. In the tab only,
// so that it survives the way over Google.
const KEY = "claudam.next";

export function rememberPage(path: string): void {
  sessionStorage.setItem(KEY, path);
}

/** Once a page behind the login is there. */
export function forgetPage(): void {
  sessionStorage.removeItem(KEY);
}

export function nextPage(): string {
  const path = sessionStorage.getItem(KEY);
  // A path of these pages, never another address.
  return path !== null && /^\/(?![/\\])/.test(path) ? path : "/environments";
}

/** After logging out: the login page, loaded afresh, so that nothing stays in memory. */
export function leave(): void {
  forgetPage();
  window.location.replace("/login");
}
