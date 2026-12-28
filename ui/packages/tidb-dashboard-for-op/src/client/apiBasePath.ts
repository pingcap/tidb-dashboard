import publicPathPrefix from '~/utils/publicPathPrefix'

export const API_HOST = publicPathPrefix

export function getApiBasePath(): string {
  return `${API_HOST}/api`
}
