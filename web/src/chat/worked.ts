/** How long ago a member last worked, as short as it is useful. */
export function workedAgo(ms: number) {
  const minutes = Math.floor(ms / 60_000);
  if (minutes < 1) return "Just now";
  if (minutes < 60) return minutes + " min";
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return hours + " h";
  const days = Math.floor(hours / 24);
  if (days < 14) return days + (days === 1 ? " day" : " days");
  return Math.floor(days / 7) + " weeks";
}
