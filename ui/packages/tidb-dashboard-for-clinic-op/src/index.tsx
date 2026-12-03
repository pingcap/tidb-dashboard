import i18next from 'i18next'
import React from 'react'
import ReactDOM from 'react-dom'

import { setupClient } from '~/client'

import App from './App'

import './styles/style.less'
import '@pingcap/tidb-dashboard-lib/dist/index.css'
import './styles/override.less'

function renderApp() {
  ReactDOM.render(
    <React.StrictMode>
      <App />
    </React.StrictMode>,
    document.getElementById('root')
  )
}

type StartOptions = {
  apiPathBase: string
  apiToken: string
}

function start({ apiPathBase, apiToken }: StartOptions) {
  // i18n
  i18next.changeLanguage('en')

  // api client
  setupClient(apiPathBase, apiToken)

  renderApp()
}

export default start
