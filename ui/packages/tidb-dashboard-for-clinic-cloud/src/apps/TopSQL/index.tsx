import React, { useMemo } from 'react'
import { TopSQLApp, TopSQLProvider } from '@pingcap/tidb-dashboard-lib'
import { getGlobalConfig } from '~/utils/globalConfig'
import { ctx } from './context'

export default function () {
  const value = useMemo(
    () => ctx(getGlobalConfig().appsConfig?.topSQL || {}),
    []
  )
  return (
    <TopSQLProvider value={value}>
      <TopSQLApp />
    </TopSQLProvider>
  )
}
