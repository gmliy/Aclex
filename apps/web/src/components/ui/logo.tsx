import React from "react";

/**
 * Aclex brand mark: line-art origami paper plane.
 * Light theme: black lines on white. Dark theme: white lines on black.
 * Follows the site theme via the `dark` class on <html> (Tailwind dark:).
 * Same artwork as the favicon in public/aclex-icon.svg.
 */
export function AclexLogo({ className }: { className?: string }) {
  return (
    <svg
      viewBox="0 0 512 512"
      className={className}
      aria-hidden="true"
      focusable="false"
    >
      <rect
        width="512"
        height="512"
        rx="112"
        className="fill-white dark:fill-[#141414]"
      />
      <path
        fill="none"
        strokeWidth="16"
        strokeLinejoin="round"
        strokeLinecap="round"
        className="stroke-black dark:stroke-white"
        d="M58 242 L454 107 M58 242 L253 231 L454 107 M58 242 L151 296 L253 231 M151 296 L177 405 L194 324 L324 399 M177 405 L245 351 M454 107 L194 324 M253 231 L258 271 M273 262 L324 399 L454 107"
      />
    </svg>
  );
}
