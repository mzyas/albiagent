import type { JSX } from "solid-js";

/** Small line icons that take the text colour. Each sits beside words or in a button that has a label. */
function Icon(props: { children: JSX.Element }) {
  return (
    <svg class="icon" viewBox="0 0 16 16" aria-hidden="true">
      {props.children}
    </svg>
  );
}

export function FolderIcon() {
  return (
    <Icon>
      <path d="M2 4.5A1 1 0 0 1 3 3.5h3.2l1.5 1.7H13a1 1 0 0 1 1 1v5.3a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1z" />
    </Icon>
  );
}

export function FolderPlusIcon() {
  return (
    <Icon>
      <path d="M8 12.5H3a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1h3.2l1.5 1.7H13a1 1 0 0 1 1 1V8M12 9.8v4.4M9.8 12h4.4" />
    </Icon>
  );
}

/** A window with its left or right panel marked off. */
export function PanelIcon(props: { side: "left" | "right" }) {
  return (
    <Icon>
      <rect x="2" y="2.5" width="12" height="11" rx="2" />
      <path d={props.side === "left" ? "M6.2 2.5v11" : "M9.8 2.5v11"} />
    </Icon>
  );
}

export function CopyIcon() {
  return (
    <Icon>
      <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
      <path d="M3.5 10.5h-.2a.8.8 0 0 1-.8-.8V3.3a.8.8 0 0 1 .8-.8h6.4a.8.8 0 0 1 .8.8v.2" />
    </Icon>
  );
}

export function CheckIcon() {
  return (
    <Icon>
      <path d="m3 8.5 3.2 3.2L13 4.8" />
    </Icon>
  );
}

export function ForkIcon() {
  return (
    <Icon>
      <circle cx="4.5" cy="3.5" r="1.5" />
      <circle cx="11.5" cy="3.5" r="1.5" />
      <circle cx="8" cy="12.5" r="1.5" />
      <path d="M4.5 5v.8A1.7 1.7 0 0 0 6.2 7.5h3.6a1.7 1.7 0 0 0 1.7-1.7V5M8 7.5V11" />
    </Icon>
  );
}

export function RollbackIcon() {
  return (
    <Icon>
      <path d="M5.5 3.5 2.5 6.5l3 3" />
      <path d="M2.5 6.5h7a4 4 0 0 1 0 8H8" />
    </Icon>
  );
}

export function EditIcon() {
  return (
    <Icon>
      <path d="M10.8 2.7a1.4 1.4 0 0 1 2 2L5.5 12l-2.8.8.8-2.8z" />
    </Icon>
  );
}
