import { appendFileSync } from 'node:fs'

appendFileSync(new URL('./send.hit', import.meta.url), 'hit\n')
process.exit(42)
