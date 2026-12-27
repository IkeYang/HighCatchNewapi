import type { Entry, Panel } from './types'

export function poolMetric(props: Panel, entry: Entry) {
  const channel = props.native.channels.find((c) => c.id === entry.channel_id)
  const actual = entry.mapping?.[props.model] ?? props.model
  return channel?.model_stats?.find(
    (stat) =>
      stat.group === props.pool.binding?.hc_group &&
      stat.model !== '__other__' &&
      (stat.model === actual || stat.model === props.model)
  )
}
