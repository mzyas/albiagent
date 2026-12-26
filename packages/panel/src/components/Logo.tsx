/**
 * The logo is Albireo, the double star: a slender four-point star with its smaller companion close at
 * the upper right, inside an outlined tile. Both stars are taller than wide and never touch. It draws
 * in `currentColor`, so it follows the text colour in every theme.
 */
export function Logo(props: { size?: number }) {
  const size = () => props.size ?? 24;
  return (
    <svg width={size()} height={size()} viewBox="0 0 24 24" role="img" aria-label="Albiagent">
      <rect x="1.8" y="1.8" width="20.4" height="20.4" rx="5.2" fill="none" stroke="currentColor" stroke-width="1.15" />
      <path
        d="M11.53 4.59Q12.13 11.8 16.49 12.78Q12.13 13.76 11.53 20.96Q10.93 13.76 6.57 12.78Q10.93 11.8 11.53 4.59Z"
        fill="currentColor"
      />
      <path
        d="M15.05 3.04Q15.34 6.5 17.43 6.97Q15.34 7.44 15.05 10.91Q14.76 7.44 12.66 6.97Q14.76 6.5 15.05 3.04Z"
        fill="currentColor"
      />
    </svg>
  );
}
