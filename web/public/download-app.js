async function loadRelease() {
  const status = document.querySelector('#status')
  const download = document.querySelector('#apk')
  const retry = document.querySelector('#retry')

  try {
    const response = await fetch('/api/app-releases/android/latest', { cache: 'no-store' })
    if (!response.ok) throw new Error('Could not load Android release')
    const { release } = await response.json()
    if (!release || !release.download_url) {
      status.textContent = '暂无已发布的 Android 版本。'
      return
    }

    const url = new URL(release.download_url, window.location.origin)
    if (url.protocol !== 'https:' && url.origin !== window.location.origin) {
      throw new Error('Invalid Android download URL')
    }

    status.textContent = `Android ${release.version_name}`
    download.href = url.href
    download.hidden = false
  } catch {
    status.textContent = '暂时无法读取安装包，请重新加载。'
    retry.hidden = false
  }
}

loadRelease()
