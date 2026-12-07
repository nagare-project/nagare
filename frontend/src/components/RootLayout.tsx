import { Outlet } from '@tanstack/react-router'
import { AppHeader } from './shell/AppHeader'
import { NavHistoryProvider } from './shell/NavHistoryContext'
import { SelfUpdateContext, useSelfUpdate } from '../hooks/useSelfUpdate'
import { UpdateContext, useUpdate } from '../hooks/useUpdate'
import { UpdateBanner } from './UpdateBanner'
import { BackgroundHint } from './BackgroundHint'
import { UnauthorizedNotice } from './UnauthorizedNotice'
import { useSettings } from '../hooks/useSettings'
import { CollectionProvider } from './media/CollectionContext'
import { SourcePlaybackProvider } from './media/SourcePlaybackContext'
import { DownloadsProvider } from './torrent/DownloadsContext'
import { DownloadToast } from './torrent/DownloadToast'
import { TorrentPlayProvider } from './torrent/TorrentPlayContext'

/**
 * 根布局：顶栏 + 新版本提示条 + 页面出口。
 * 更新状态在这里只加载一次，经 UpdateContext 共享给设置页的更新卡 ——
 * 三个页面共用同一条提示，不必各自复制逻辑。
 *
 * 一键更新流程同样挂在这里：它要跨几分钟（下载 + 校验 + 等重启），
 * 挂在设置页上的话用户一切页面就把整个流程卸载了。
 */
export function RootLayout() {
  const update = useUpdate()
  const selfUpdate = useSelfUpdate()
  // 只为「关掉标签页不会退出」那条提示读一次设置：它要知道后台形态才能措辞。
  const settings = useSettings()
  const settingsData = settings.state.phase === 'ready' ? settings.state.data : null
  // 设置接口 401 = 这个浏览器没有 token，所有页面都打不开；在这里统一给恢复指引，
  // 不让各页面各自把「缺少或错误的鉴权 token」当普通错误裸露出来。
  const unauthorized = settings.state.phase === 'unauthorized'
  return (
    <NavHistoryProvider>
      <UpdateContext.Provider value={update}>
        <SelfUpdateContext.Provider value={selfUpdate}>
          <CollectionProvider><TorrentPlayProvider><DownloadsProvider><SourcePlaybackProvider><AppHeader />
            <div className="app-main">
              <UpdateBanner
                view={update.state.phase === 'ready' ? update.state.data : null}
                selfUpdate={selfUpdate}
              />
              <BackgroundHint
                mode={settingsData?.background?.mode ?? null}
                platform={settingsData?.platform ?? null}
              />
              {unauthorized ? <UnauthorizedNotice /> : <Outlet />}
            </div>
            <DownloadToast />
          </SourcePlaybackProvider></DownloadsProvider></TorrentPlayProvider></CollectionProvider>
        </SelfUpdateContext.Provider>
      </UpdateContext.Provider>
    </NavHistoryProvider>
  )
}
