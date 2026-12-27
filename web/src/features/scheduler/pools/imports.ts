import { z } from 'zod'

const schema = z.object({
  producer: z.string().min(1).max(128),
  events: z.array(z.record(z.string(), z.unknown())).min(1).max(500),
})

export function parseImportBatch(text: string) {
  try {
    if (
      new TextEncoder().encode(text).length > 1024 * 1024 ||
      /("password"|"authorization"|"secret"|"api_key"|"token"|"prompt"|"response_body"|sk-[a-z0-9]{12,})/i.test(
        text
      )
    ) {
      return null
    }
    const parsed = schema.safeParse(JSON.parse(text) as unknown)
    return parsed.success ? parsed.data : null
  } catch {
    return null
  }
}
