/**
 * The picture of the sign-in page: requests of an agent pass the gate in its
 * pod, which routes them to models, tools and agents or stops them. Its colors
 * are fixed, because its panel has the same ground in both themes.
 */
export function SignInArt({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 400 340" className={className} fill="none" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <path d="M150 40l112.6 65v130L150 300 37.4 235V105z" fill="#2f55e0" stroke="#5c7cf2" strokeWidth={3} />
      <path d="M91 150v-13" stroke="#aebfff" strokeWidth={3} />
      <circle cx={91} cy={133} r={4} fill="#aebfff" />
      <rect x={66} y={150} width={50} height={40} rx={12} fill="#1f35a3" stroke="#aebfff" strokeWidth={3} />
      <path d="M82 166v8M100 166v8" stroke="#fff" strokeWidth={5} />
      <path d="M128 170h28" stroke="#aebfff" strokeWidth={4} strokeDasharray="1 11" />
      <path d="M172 104v132" stroke="#fff" strokeWidth={13} />
      <path d="M186 146l130-72M190 170h126" stroke="#fff" strokeWidth={5} />
      <path d="M186 194l62 35" stroke="#ff9d9d" strokeWidth={5} />
      <path d="M262 225l-2 20M250 236l21-2" stroke="#ff9d9d" strokeWidth={5} />
      <circle cx={334} cy={64} r={19} fill="#5fe3c0" />
      <circle cx={336} cy={170} r={19} fill="#5fe3c0" />
      <path d="M290 254l44 25" stroke="#5c7cf2" strokeWidth={4} strokeDasharray="1 12" />
      <circle cx={350} cy={288} r={17} stroke="#5c7cf2" strokeWidth={3} strokeDasharray="7 8" />
    </svg>
  );
}
