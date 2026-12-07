import React, { useContext } from 'react'
import { Result } from 'antd'
import { LockOutlined } from '@ant-design/icons'
import { Card, Root, ParamsPageWrapper } from '@lib/components'
import { HashRouter as Router, Route, Routes } from 'react-router-dom'
import { useTranslation } from 'react-i18next'

import { useLocationChange } from '@lib/hooks/useLocationChange'
import { addTranslations } from '@lib/utils/i18n'
import { store } from '@lib/utils/store'

import { LogSearch, LogSearchHistory, LogSearchDetail } from './pages'
import { SearchLogsContext } from './context'
import translations from './translations'

addTranslations(translations)

function useLogSearchDisabled() {
  return store.useState((s) => s.appInfo?.enable_log_search) === false
}

function LogSearchDisabledNotice() {
  const { t } = useTranslation()

  return (
    <Card>
      <Result
        status="warning"
        icon={<LockOutlined />}
        title={t('search_logs.disabled.title')}
        subTitle={t('search_logs.disabled.description')}
      />
    </Card>
  )
}

function AppRoutes() {
  useLocationChange()
  const logSearchDisabled = useLogSearchDisabled()

  if (logSearchDisabled) {
    // The backend rejects every /logs/* request while Log Search is disabled;
    // do not mount any page that would send such requests.
    return <LogSearchDisabledNotice />
  }

  return (
    <Routes>
      <Route path="/search_logs" element={<LogSearch />} />
      <Route path="/search_logs/history" element={<LogSearchHistory />} />
      <Route
        path="/search_logs/detail"
        element={
          <ParamsPageWrapper>
            <LogSearchDetail />
          </ParamsPageWrapper>
        }
      />
    </Routes>
  )
}

export default function () {
  const ctx = useContext(SearchLogsContext)
  if (ctx === null) {
    throw new Error('SearchLogsContext must not be null')
  }

  return (
    <Root>
      <Router>
        <AppRoutes />
      </Router>
    </Root>
  )
}

export * from './context'
