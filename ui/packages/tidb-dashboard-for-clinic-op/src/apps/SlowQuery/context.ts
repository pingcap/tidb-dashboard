import i18next from 'i18next'
import {
  ISlowQueryDataSource,
  ISlowQueryContext,
  ReqConfig
} from '@pingcap/tidb-dashboard-lib'

import client from '~/client'

export type DsExtra = {
  oid: string
  cid: string
  itemID: string
  beginTime: number
  endTime: number
}

type ClinicSlowQuery = {
  id?: string
  digest?: string
  connection_id?: string | number
  timestamp?: number
}

const LEGACY_LOOKUP_LIMIT = 100

class DataSource implements ISlowQueryDataSource {
  constructor(public extra: DsExtra) {}

  private get requestParams() {
    return {
      xCsrfToken: client.getToken(),
      oid: this.extra.oid,
      cid: this.extra.cid,
      itemID: this.extra.itemID
    }
  }

  getDatabaseList(beginTime: number, endTime: number, options?: ReqConfig) {
    // return Promise.reject(new Error('no need to implemented'))
    return Promise.resolve({
      data: [],
      status: 200,
      statusText: 'ok',
      headers: {},
      config: {}
    } as any)
  }

  infoListResourceGroupNames(options?: ReqConfig) {
    // return Promise.reject(new Error('no need to implemented'))
    return Promise.resolve({
      data: [],
      status: 200,
      statusText: 'ok',
      headers: {},
      config: {}
    } as any)
  }

  slowQueryAvailableFieldsGet(options?: ReqConfig) {
    // return Promise.reject(new Error('no need to implemented'))
    return Promise.resolve({
      data: [],
      status: 200,
      statusText: 'ok',
      headers: {},
      config: {}
    } as any)
  }

  slowQueryListGet(
    beginTime?: number,
    db?: Array<string>,
    desc?: boolean,
    digest?: string,
    endTime?: number,
    fields?: string,
    limit?: number,
    orderBy?: string,
    plans?: Array<string>,
    resourceGroup?: Array<string>,
    text?: string,
    showInternal?: boolean,
    options?: ReqConfig
  ) {
    return client.getInstance().orgsOidClustersCidSlowqueriesGet(
      {
        ...this.requestParams,
        beginTime,
        endTime,
        db,
        limit,
        text,
        orderBy,
        desc,
        plans,
        digest
      },
      options
    )
  }

  private async resolveLegacyQueryId(
    connectId?: string,
    digest?: string,
    timestamp?: number,
    options?: ReqConfig
  ) {
    const second = Math.floor(timestamp ?? NaN)
    const lookupError = new Error(i18next.t('error.api.slow_query.legacy_link'))
    if (!connectId || !digest || !Number.isSafeInteger(second) || second <= 0) {
      throw lookupError
    }

    const { data } = await client
      .getInstance()
      .orgsOidClustersCidSlowqueriesGet(
        {
          ...this.requestParams,
          beginTime: second,
          endTime: second + 1,
          digest,
          limit: LEGACY_LOOKUP_LIMIT
        },
        options
      )
    // The list can include other digests. A capped result cannot prove uniqueness.
    if (data.length >= LEGACY_LOOKUP_LIMIT) {
      throw lookupError
    }
    const matches = (data as ClinicSlowQuery[]).filter(
      (row) =>
        row.digest === digest &&
        row.connection_id != null &&
        String(row.connection_id) === connectId &&
        row.timestamp === second
    )
    if (matches.length !== 1 || !matches[0].id) {
      throw lookupError
    }
    return matches[0].id
  }

  async slowQueryDetailGet(
    connectId?: string,
    digest?: string,
    timestamp?: number,
    options?: ReqConfig,
    queryId?: string
  ) {
    const id =
      queryId ||
      (await this.resolveLegacyQueryId(connectId, digest, timestamp, options))
    return client.getInstance().orgsOidClustersCidSlowqueriesQueryidGet(
      {
        ...this.requestParams,
        queryid: id
      },
      options
    )
  }

  slowQueryDownloadTokenPost(request: any, options?: ReqConfig) {
    return Promise.reject(new Error('no need to implemented'))
    // return Promise.resolve({
    //   data: '',
    //   status: 200,
    //   statusText: 'ok',
    //   headers: {},
    //   config: {}
    // })
  }
}

export const ctx: (extra: DsExtra) => ISlowQueryContext = (extra) => ({
  ds: new DataSource(extra),
  cfg: {
    apiPathBase: client.getBasePath(),
    enableExport: false,
    showDBFilter: false,
    showDigestFilter: false,
    showResourceGroupFilter: true
  }
})
