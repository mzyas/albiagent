/**
 * The logo is Albireo, the double star, reduced to plain shapes: a solid disc for the larger star and
 * an open ring for its companion, inside an outlined tile. Fill against outline keeps the pair apart
 * without a second colour. It draws in `currentColor`, so it follows the text colour in either theme.
 */
export function Logo(props: { size?: number }) {
  const size = () => props.size ?? 24;
  return (
    <svg width={size()} height={size()} viewBox="0 0 24 24" role="img" aria-label="Albiagent">
      <rect x="1.8" y="1.8" width="20.4" height="20.4" rx="5.2" fill="none" stroke="currentColor" stroke-width="1.6" />
      <circle cx="9.82" cy="13.96" r="3.02" fill="currentColor" />
      <circle cx="14.86" cy="9.35" r="1.8" fill="none" stroke="currentColor" stroke-width="1.08" />
    </svg>
  );
}
