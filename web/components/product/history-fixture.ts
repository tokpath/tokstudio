import {useSyncExternalStore} from "react";

// jsdom does not install the App Router's subscription to history.
function subscribe(notify:()=>void) {
  window.addEventListener("popstate", notify);
  return ()=>window.removeEventListener("popstate", notify);
}

export function usePathname() {
  return window.location.pathname;
}
export function useSearchParams() {
  return new URLSearchParams(useSyncExternalStore(subscribe,()=>window.location.search));
}
export function useRouter() {
  return {replace:(url:string)=>window.history.replaceState(null,"",url)};
}
