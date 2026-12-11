import { describe, expect, it } from 'vitest'
import { segments } from './LineChart'

describe('a chart over a downtime', () => {
  it('breaks its lines over the gap instead of drawing zeros', () => {
    const times = [0, 1, 2, 3, 4, 5]
    expect(segments(times)).toEqual([[0, 1, 2, 3, 4, 5]])
    expect(segments(times, [1, 4])).toEqual([
      [0, 1],
      [4, 5],
    ])
    expect(segments(times, [-10, 10])).toEqual([])
  })
})
