// Purpose: Recover the page when an overlay teardown leaves stale interaction locks.
// Related files:
//   frontend/src/main.tsx
//   frontend/src/features/models/components/data-table-row-actions.tsx
// Rules:
//   .agents/rules/frontend-general.md

// Overlay teardown guard.
//
// Radix keeps an overlay mounted until its exit animation finishes and only
// then restores the page state it changed while open (aria-hidden on the app
// root, the body pointer-events lock). When the exit animation never completes
// - a background/occluded window pauses the document timeline, so the CSS
// animation stays "pending" - the overlay stays mounted, the page keeps the
// old aria-hidden and pointer lock, and interactions stop working. The
// symptoms are a console warning ("Blocked aria-hidden ... descendant retained
// focus") plus clicks doing nothing until a reload.
//
// This guard watches for that state and repairs it: whenever no overlay is
// open for a short grace period, any leftover aria-hidden on the focused
// element's ancestors or top-level app containers is removed, the body
// pointer/scroll locks are released, and closed-but-still-rendered overlay
// nodes are hidden (restored automatically if they open again). It is a no-op
// while overlays are open and while they animate normally.

const OPEN_LAYER_SELECTOR = [
  '[role="dialog"][data-state="open"]',
  '[role="alertdialog"][data-state="open"]',
  '[role="menu"][data-state="open"]',
  '[role="listbox"][data-state="open"]',
  '[role="tooltip"][data-state="open"]',
  '[data-radix-popper-content-wrapper] > [data-state="open"]',
].join(',');

const CLOSED_LAYER_SELECTOR = [
  '[role="menu"][data-state="closed"]',
  '[role="listbox"][data-state="closed"]',
  '[role="dialog"][data-state="closed"]',
  '[role="alertdialog"][data-state="closed"]',
  '[role="tooltip"][data-state="closed"]',
].join(',');

// Wait past the longest exit animation (~200ms) before repairing anything, so
// normally closing overlays are never touched.
const SETTLE_MS = 700;
const CHECK_INTERVAL_MS = 400;

const INSTALLED_FLAG = '__axonhubOverlayGuardInstalled';

function isAnyLayerOpen(): boolean {
  return document.querySelector(OPEN_LAYER_SELECTOR) !== null;
}

function isVisiblyRendered(element: Element): boolean {
  const style = getComputedStyle(element);
  return style.display !== 'none' && style.visibility !== 'hidden' && style.opacity !== '0';
}

function clearHiddenAttribute(element: Element) {
  if (element.getAttribute('aria-hidden') === 'true') {
    element.removeAttribute('aria-hidden');
    // The aria-hidden helper that Radix uses records its bookkeeping in this
    // attribute; removing it keeps later hide/restore cycles consistent.
    element.removeAttribute('data-aria-hidden');
  }
}

function hasInteractiveContent(element: Element): boolean {
  return element.querySelector('button,a,input,select,textarea,[role="button"],[tabindex]') !== null;
}

function restorePageState() {
  const body = document.body;

  if (body.style.pointerEvents === 'none') {
    body.style.removeProperty('pointer-events');
  }

  if (body.hasAttribute('data-scroll-locked')) {
    body.removeAttribute('data-scroll-locked');
    body.style.removeProperty('overflow');
    body.style.removeProperty('margin-right');
    body.style.removeProperty('padding-right');
  }

  // aria-hidden left on the focused element's ancestors is exactly the state
  // the browser warns about, and it must never survive a closed overlay.
  let node: Element | null = document.activeElement;
  while (node && node !== body) {
    clearHiddenAttribute(node);
    node = node.parentElement;
  }

  // Top-level app containers can also keep stale hide/lock attributes without
  // focus being inside them (for example when the user clicks elsewhere).
  const queue: Array<{ element: Element; depth: number }> = Array.from(body.children).map((element) => ({ element, depth: 0 }));
  while (queue.length > 0) {
    const { element, depth } = queue.shift()!;
    if (hasInteractiveContent(element)) {
      clearHiddenAttribute(element);
      if ((element as HTMLElement).style.pointerEvents === 'none') {
        (element as HTMLElement).style.removeProperty('pointer-events');
      }
    }
    if (depth >= 2) continue;
    for (const child of Array.from(element.children)) {
      queue.push({ element: child, depth: depth + 1 });
    }
  }
}

function neutralizeStuckLayer(element: HTMLElement) {
  if (element.dataset.overlayGuard === 'hidden') return;

  element.dataset.overlayGuard = 'hidden';

  // If the same node is reused for a future open, lift the override again.
  const observer = new MutationObserver(() => {
    if (element.getAttribute('data-state') === 'open') {
      element.style.removeProperty('display');
      delete element.dataset.overlayGuard;
      observer.disconnect();
    }
  });
  observer.observe(element, { attributes: true, attributeFilter: ['data-state'] });

  element.style.setProperty('display', 'none', 'important');
}

function repairStuckOverlays() {
  const body = document.body;
  if (!body) return;

  if (isAnyLayerOpen()) {
    lastLayerSeenAt = Date.now();
    return;
  }

  if (Date.now() - lastLayerSeenAt < SETTLE_MS) {
    return;
  }

  restorePageState();

  for (const element of Array.from(document.querySelectorAll<HTMLElement>(CLOSED_LAYER_SELECTOR))) {
    if (isVisiblyRendered(element)) {
      neutralizeStuckLayer(element);
    }
  }
}

let lastLayerSeenAt = Date.now();
let intervalId: number | undefined;

export function installOverlayGuard() {
  if (typeof window === 'undefined') return;
  const global = window as unknown as Record<string, unknown>;
  if (global[INSTALLED_FLAG]) return;
  global[INSTALLED_FLAG] = true;

  lastLayerSeenAt = Date.now();
  intervalId = window.setInterval(repairStuckOverlays, CHECK_INTERVAL_MS);
  // A window returning to the foreground is the most likely moment for stuck
  // animations to finish or be abandoned; check right away then.
  window.addEventListener('focus', repairStuckOverlays);
  document.addEventListener('visibilitychange', repairStuckOverlays);
  void intervalId;
}
