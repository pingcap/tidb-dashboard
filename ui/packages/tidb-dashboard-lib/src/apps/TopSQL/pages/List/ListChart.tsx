import {
  Axis,
  BarSeries,
  Chart,
  Position,
  ScaleType,
  Settings,
  BrushEndListener
} from '@elastic/charts'
import { orderBy as lodashOrderBy, toPairs } from 'lodash'
import React, { useContext, useMemo, useState, forwardRef } from 'react'
import { getValueFormat } from '@baurine/grafana-value-formats'
import { TopsqlSummaryItem, TopsqlSummaryByItem } from '@lib/client'
import { useTranslation } from 'react-i18next'
import { useChange } from '@lib/utils/useChange'
import { DEFAULT_CHART_SETTINGS, timeTickFormatter } from '@lib/utils/charts'
import { AggLevel, OrderBy } from './List'
import { TopSQLContext } from '../../context'
import {
  buildResponseChartData,
  getTopSQLRecordKey,
  TopSQLSummaryItem
} from '../../utils/response'

export interface ListChartProps {
  data: any[]
  timeWindowSize: number
  readBucketSeconds: number
  groupBy: string
  orderBy: OrderBy
  timeRangeTimestamp: [number, number]
  onBrushEnd: BrushEndListener
  showKeyspace?: boolean
}

const isQueryAggLevel = (groupBy: string) => {
  // default is query
  return !(
    groupBy === AggLevel.Table ||
    groupBy === AggLevel.Schema ||
    groupBy === AggLevel.Region
  )
}

const getAxisTitle = (orderBy: OrderBy, t: any): string => {
  switch (orderBy) {
    case OrderBy.NetworkBytes:
      return t('topsql.chart.network_bytes') || 'Network Bytes'
    case OrderBy.LogicalIoBytes:
      return t('topsql.chart.logical_io_bytes') || 'Logical IO Bytes'
    case OrderBy.LogicalReadBytes:
      return t('topsql.chart.logical_read_bytes') || 'Logical Read Bytes'
    case OrderBy.LogicalWriteBytes:
      return t('topsql.chart.logical_write_bytes') || 'Logical Write Bytes'
    case OrderBy.RocksdbBlockReadCount:
      return t('topsql.chart.rocksdb_block_read_count') || 'Read IOPS'
    case OrderBy.CpuTime:
    default:
      return t('topsql.chart.cpu_time')
  }
}

const getAxisTickFormatter = (orderBy: OrderBy) => {
  switch (orderBy) {
    case OrderBy.NetworkBytes:
      return (v: number, decimals: number) =>
        getValueFormat('bytes')(v, decimals)
    case OrderBy.LogicalIoBytes:
      return (v: number, decimals: number) =>
        getValueFormat('bytes')(v, decimals)
    case OrderBy.LogicalReadBytes:
    case OrderBy.LogicalWriteBytes:
      return (v: number, decimals: number) =>
        getValueFormat('bytes')(v, decimals)
    case OrderBy.RocksdbBlockReadCount:
      return (v: number, decimals: number) =>
        getValueFormat('iops')(v, decimals)
    case OrderBy.CpuTime:
    default:
      return (v: number, decimals: number) => getValueFormat('ms')(v, decimals)
  }
}

export const ListChart = forwardRef<Chart, ListChartProps>(
  (
    {
      onBrushEnd,
      data,
      groupBy,
      orderBy,
      timeWindowSize,
      readBucketSeconds,
      timeRangeTimestamp,
      showKeyspace
    },
    ref
  ) => {
    const { t } = useTranslation()
    const ctx = useContext(TopSQLContext)
    const preserveResponseOrder = !!ctx?.cfg.preserveResponseOrder
    // And we need update all the data at the same time and let the chart refresh only once for a better experience.
    const [bundle, setBundle] = useState({
      data,
      groupBy,
      orderBy,
      timeWindowSize,
      readBucketSeconds,
      timeRangeTimestamp
    })
    const { chartData } = useChartData(
      bundle.data,
      bundle.groupBy,
      bundle.orderBy,
      preserveResponseOrder,
      bundle.readBucketSeconds
    )
    const { digestMap } = useDigestMap(
      bundle.data,
      bundle.groupBy,
      preserveResponseOrder
    )
    const responseRecords = useMemo(() => {
      const records: Record<string, TopSQLSummaryItem> = {}
      if (preserveResponseOrder)
        bundle.data.forEach((record) => {
          records[getTopSQLRecordKey(record)] = record
        })
      return records
    }, [bundle.data, preserveResponseOrder])

    useChange(() => {
      setBundle({
        data,
        groupBy,
        orderBy,
        timeWindowSize,
        readBucketSeconds,
        timeRangeTimestamp
      })
    }, [data, groupBy, orderBy, readBucketSeconds])

    return (
      <Chart ref={ref}>
        <Settings
          {...DEFAULT_CHART_SETTINGS}
          showLegend={false}
          onBrushEnd={onBrushEnd}
          xDomain={{
            // Why do we want this? Because some data point may be missing. ech cannot know an
            // accurate interval.
            minInterval: bundle.timeWindowSize * 1000,
            min: bundle.timeRangeTimestamp[0] * 1000,
            max: bundle.timeRangeTimestamp[1] * 1000
          }}
        />
        <Axis
          id="bottom"
          position={Position.Bottom}
          showOverlappingTicks
          tickFormat={timeTickFormatter(bundle.timeRangeTimestamp)}
        />
        <Axis
          id="left"
          title={getAxisTitle(bundle.orderBy, t)}
          position={Position.Left}
          showOverlappingTicks
          tickFormat={(v) => getAxisTickFormatter(bundle.orderBy)(v, 1)}
          ticks={5}
        />
        {Object.keys(chartData).map((originText) => {
          const sql = digestMap?.[originText] || ''
          const responseRecord = responseRecords[originText]
          let text = sql
          if (preserveResponseOrder ? responseRecord?.is_other : !originText) {
            text = t('topsql.table.others')
            // is unknown text
          } else if (!sql) {
            if (isQueryAggLevel(bundle.groupBy)) {
              // cannot find the sql text, but we agg by sql
              text = `(SQL ${(responseRecord?.sql_digest ?? originText).slice(
                0,
                8
              )})`
            } else {
              text = originText
            }
          } else {
            // text too long, show a part of it
            text = sql.length > 50 ? `${sql.slice(0, 50)}...` : sql
          }

          if (showKeyspace && responseRecord?.keyspace != null) {
            text = `${text} [${responseRecord.keyspace}]`
          }
          return (
            <BarSeries
              key={originText}
              id={originText}
              xScaleType={ScaleType.Time}
              yScaleType={ScaleType.Linear}
              xAccessor={0}
              yAccessors={[1]}
              stackAccessors={[0]}
              data={chartData[originText]}
              name={text}
            />
          )
        })}
        {Object.keys(chartData).length === 0 && (
          // When there is no data, supply an empty one to preserve the axis.
          <BarSeries
            id="_placeholder"
            hideInLegend
            xScaleType={ScaleType.Time}
            yScaleType={ScaleType.Linear}
            xAccessor={0}
            yAccessors={[1]}
            data={[
              [bundle.timeRangeTimestamp[0] * 1000, null],
              [bundle.timeRangeTimestamp[1] * 1000, null]
            ]}
          />
        )}
      </Chart>
    )
  }
)

function useDigestMap(
  seriesDataO: any[] = [],
  groupBy: string,
  preserveResponseOrder: boolean
) {
  const digestMap = useMemo(() => {
    if (!seriesDataO) {
      return {}
    }
    if (!isQueryAggLevel(groupBy)) {
      return {}
    }
    let seriesData = seriesDataO as TopsqlSummaryItem[]
    if (!seriesData) {
      return {}
    }
    return seriesData.reduce((prev, record) => {
      prev[
        preserveResponseOrder ? getTopSQLRecordKey(record) : record.sql_digest!
      ] = record.sql_text
      return prev
    }, {} as { [digest: string]: string | undefined })
  }, [seriesDataO, groupBy, preserveResponseOrder])
  return { digestMap }
}

function useChartData(
  seriesDataO: any[],
  groupBy: string,
  orderBy: OrderBy,
  preserveResponseOrder: boolean,
  readBucketSeconds: number
) {
  let chartData: Record<string, Array<[number, number]>> = {}
  chartData = useMemo(() => {
    if (preserveResponseOrder)
      return buildResponseChartData(
        seriesDataO || [],
        orderBy,
        readBucketSeconds
      )
    if (!seriesDataO) {
      return {}
    }
    const bucketSeconds =
      orderBy === OrderBy.RocksdbBlockReadCount ? readBucketSeconds : 1
    if (isQueryAggLevel(groupBy)) {
      let seriesData = seriesDataO as TopsqlSummaryItem[]
      // Group by SQL digest + timestamp and sum their values
      const valuesByDigestAndTs: Record<string, Record<number, number>> = {}
      const sumValueByDigest: Record<string, number> = {}

      // Get the value getter function based on orderBy
      const getValue = (values: any, i: number): number => {
        switch (orderBy) {
          case OrderBy.NetworkBytes:
            return values.network_bytes?.[i] || 0
          case OrderBy.LogicalIoBytes:
            return values.logical_io_bytes?.[i] || 0
          case OrderBy.LogicalReadBytes:
            return values.logical_read_bytes?.[i] || 0
          case OrderBy.LogicalWriteBytes:
            return values.logical_write_bytes?.[i] || 0
          case OrderBy.RocksdbBlockReadCount:
            return values.rocksdb_block_read_count?.[i] || 0
          case OrderBy.CpuTime:
          default:
            return values.cpu_time_ms?.[i] || 0
        }
      }

      seriesData.forEach((series) => {
        const seriesDigest = series.sql_digest!

        if (!valuesByDigestAndTs[seriesDigest]) {
          valuesByDigestAndTs[seriesDigest] = {}
        }
        const map = valuesByDigestAndTs[seriesDigest]
        let sum = 0
        series.plans?.forEach((values) => {
          values.timestamp_sec?.forEach((t, i) => {
            const value = getValue(values, i)
            if (!map[t]) {
              map[t] = value
            } else {
              map[t] += value
            }
            sum += value
          })
        })

        if (!sumValueByDigest[seriesDigest]) {
          sumValueByDigest[seriesDigest] = 0
        }
        sumValueByDigest[seriesDigest] += sum
      })

      // Order by digest
      const orderedDigests = lodashOrderBy(
        toPairs(sumValueByDigest),
        ['1'],
        ['desc']
      )
        .filter((v) => v[1] > 0)
        .map((v) => v[0])

      const datumByDigest: Record<string, Array<[number, number]>> = {}
      for (const digest of orderedDigests) {
        const datum: Array<[number, number]> = []

        const valuesByTs = valuesByDigestAndTs[digest]
        for (const ts in valuesByTs) {
          const value = valuesByTs[ts]
          datum.push([
            Number(ts),
            bucketSeconds === 1 ? value : value / bucketSeconds
          ])
        }

        datumByDigest[digest] = datum
      }

      return datumByDigest
    } else {
      let seriesData = seriesDataO as TopsqlSummaryByItem[]
      const datumBy: Record<string, Array<[number, number]>> = {}

      // Get the value getter function based on orderBy
      const getValue = (series: any, i: number): number => {
        switch (orderBy) {
          case OrderBy.NetworkBytes:
            return series.network_bytes?.[i] || 0
          case OrderBy.LogicalIoBytes:
            return series.logical_io_bytes?.[i] || 0
          case OrderBy.LogicalReadBytes:
            return series.logical_read_bytes?.[i] || 0
          case OrderBy.LogicalWriteBytes:
            return series.logical_write_bytes?.[i] || 0
          case OrderBy.RocksdbBlockReadCount:
            return series.rocksdb_block_read_count?.[i] || 0
          case OrderBy.CpuTime:
          default:
            return series.cpu_time_ms?.[i] || 0
        }
      }

      seriesData.forEach((series) => {
        const key = series.text!
        if (!datumBy[key]) {
          datumBy[key] = []
        }
        series.timestamp_sec?.forEach((t, i) => {
          const value = getValue(series, i)
          if (value > 0) {
            datumBy[key].push([
              t,
              bucketSeconds === 1 ? value : value / bucketSeconds
            ])
          }
        })
      })
      return datumBy
    }
  }, [seriesDataO, groupBy, orderBy, preserveResponseOrder, readBucketSeconds])

  return {
    chartData
  }
}
