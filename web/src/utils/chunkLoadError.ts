export function isChunkLoadLikeError(error: unknown): boolean {
  const message = error instanceof Error ? error.message : typeof error === 'string' ? error : ''
  return /Loading chunk|ChunkLoadError|dynamically imported module|Importing a module script failed|Unable to preload CSS/i.test(message)
}
