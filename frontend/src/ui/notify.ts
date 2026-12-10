export function notify(message: string): void {
  window.dispatchEvent(new CustomEvent<string>("pyxi:notify", { detail: message }));
}
