<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { ArrowDownload24Regular, Pause24Regular, Play24Regular, Speaker224Regular, SpeakerMute24Regular } from '@vicons/fluent'
import { callQuality } from '../../services/call-quality'
import { formatPlaybackTime, playbackProgress } from '../../utils/audioPlayback'

const props = defineProps<{ callId: string }>()
const emit = defineEmits<{ position: [ms: number]; ready: [available: boolean] }>()

const audio = ref<HTMLAudioElement>()
const source = ref('')
const loading = ref(true)
const error = ref('')
const playing = ref(false)
const currentTime = ref(0)
const duration = ref(0)
const speed = ref(1)
const muted = ref(false)
const available = computed(() => duration.value > 0 && !error.value)
const progress = computed(() => playbackProgress(currentTime.value, duration.value))
let request: AbortController | undefined

function release() {
  request?.abort()
  audio.value?.pause()
  if (source.value) URL.revokeObjectURL(source.value)
  source.value = ''
}
async function load() {
  release()
  const controller = new AbortController()
  request = controller
  loading.value = true
  error.value = ''
  currentTime.value = 0
  duration.value = 0
  playing.value = false
  emit('position', 0)
  try {
    const recording = await callQuality.audio(props.callId, controller.signal)
    if (!controller.signal.aborted) source.value = URL.createObjectURL(recording)
  } catch {
    if (!controller.signal.aborted) error.value = '录音暂时不可用'
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}
function metadata() {
  const media = audio.value
  if (!media) return
  duration.value = Number.isFinite(media.duration) ? media.duration : 0
  media.playbackRate = speed.value
  media.muted = muted.value
}
function updateTime() {
  currentTime.value = audio.value?.currentTime || 0
  emit('position', currentTime.value * 1000)
}
async function play() {
  const media = audio.value
  if (!media || !available.value) return
  try {
    await media.play()
  } catch (reason) {
    // Pausing or replacing the audio element can interrupt a pending play().
    if (audio.value !== media || (reason instanceof DOMException && reason.name === 'AbortError')) return
    error.value = '录音播放失败，请重试'
  }
}
function seek(seconds: number, resume = false) {
  const media = audio.value
  if (!media || !available.value || !Number.isFinite(seconds)) return
  media.currentTime = Math.max(0, Math.min(seconds, duration.value))
  updateTime()
  if (resume && media.paused) void play()
}
function togglePlayback() {
  const media = audio.value
  if (!media) return
  if (!media.paused) media.pause()
  else {
    if (media.ended) seek(0)
    void play()
  }
}
function changeSpeed(event: Event) {
  speed.value = Number((event.target as HTMLSelectElement).value)
  if (audio.value) audio.value.playbackRate = speed.value
}
function toggleMuted() {
  muted.value = !muted.value
  if (audio.value) audio.value.muted = muted.value
}
function mediaError() {
  if (!source.value) return
  playing.value = false
  error.value = '录音无法播放，请重试'
}

watch(() => props.callId, load, { immediate: true })
watch(available, value => emit('ready', value), { immediate: true })
onUnmounted(release)
defineExpose({ seek })
</script>

<template>
  <section class="ui-card player" aria-label="通话录音">
    <div v-if="loading" class="player-state" role="status">正在载入录音</div>
    <div v-else-if="error" class="player-state" role="alert">
      {{ error }} <el-button text type="primary" @click="load">重试</el-button>
    </div>
    <div v-else class="player-controls">
      <button type="button" class="play-button" :disabled="!available" :aria-label="playing ? '暂停录音' : '播放录音'" @click="togglePlayback">
        <el-icon><Pause24Regular v-if="playing" /><Play24Regular v-else /></el-icon>
      </button>
      <div class="player-timeline">
        <label for="quality-playback-progress">录音进度</label>
        <input id="quality-playback-progress" type="range" :disabled="!available" :max="duration" min="0" step="0.1"
          :value="currentTime" :style="{ '--progress': progress + '%' }" @input="seek(Number(($event.target as HTMLInputElement).value))">
      </div>
      <span class="player-time">{{ formatPlaybackTime(currentTime) }} / {{ formatPlaybackTime(duration) }}</span>
      <div class="player-tools">
        <button type="button" class="tool-button" :disabled="!available" aria-label="后退 10 秒" @click="seek(currentTime - 10)">−10 秒</button>
        <button type="button" class="tool-button" :disabled="!available" aria-label="前进 10 秒" @click="seek(currentTime + 10)">+10 秒</button>
        <select class="tool-button" :value="speed" aria-label="播放倍速" @change="changeSpeed">
          <option v-for="rate in [0.75, 1, 1.25, 1.5, 2]" :key="rate" :value="rate">{{ rate }}×</option>
        </select>
        <button type="button" class="tool-button icon-button" :aria-label="muted ? '恢复录音声音' : '静音录音'" :aria-pressed="muted" @click="toggleMuted">
          <el-icon><SpeakerMute24Regular v-if="muted" /><Speaker224Regular v-else /></el-icon>
        </button>
        <a class="tool-button icon-button" :href="source" download="通话录音.mp3" aria-label="下载录音" title="下载录音">
          <el-icon><ArrowDownload24Regular /></el-icon>
        </a>
      </div>
    </div>
    <audio v-if="source" ref="audio" :src="source" preload="metadata"
      @loadedmetadata="metadata" @durationchange="metadata" @timeupdate="updateTime" @seeked="updateTime"
      @play="playing = true" @pause="playing = false" @ended="playing = false" @error="mediaError" />
  </section>
</template>

<style scoped>
.player { background: var(--ui-surface); box-shadow: var(--ui-shadow-sm); padding: 12px 16px; }
.player-state { min-height: 36px; display: flex; align-items: center; gap: 8px; color: var(--ui-text-muted); font-size: 13px; }
.player-controls { display: grid; grid-template-columns: 42px minmax(64px, 1fr) auto auto; align-items: center; gap: 12px; }
.play-button { width: 42px; height: 42px; display: grid; place-items: center; border: 0; border-radius: 50%; background: var(--ui-primary-solid); color: #fff; cursor: pointer; font-size: 20px; }
.player-timeline { position: relative; min-width: 0; display: flex; align-items: center; }
.player-timeline label { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
.player-timeline input { width: 100%; height: 5px; appearance: none; cursor: pointer; margin: 9px 0; border-radius: 4px; background: linear-gradient(to right, var(--ui-accent) var(--progress), var(--ui-border) var(--progress)); }
.player-timeline input::-webkit-slider-thumb { appearance: none; width: 13px; height: 13px; border-radius: 50%; background: var(--ui-accent); }
.player-timeline input::-moz-range-thumb { width: 13px; height: 13px; border: 0; border-radius: 50%; background: var(--ui-accent); }
.player-time { color: var(--ui-text-muted); font: 12px var(--ui-font-mono); white-space: nowrap; }
.player-tools { display: flex; gap: 5px; align-items: center; }
.tool-button { display: inline-flex; justify-content: center; align-items: center; min-height: 30px; padding: 0 7px; border-radius: 6px; border: 1px solid var(--ui-border); background: var(--ui-surface); color: var(--ui-text); font: inherit; font-size: 12px; white-space: nowrap; cursor: pointer; text-decoration: none; }
.tool-button:hover { background: var(--ui-surface-muted); }
.icon-button { width: 30px; padding: 0; font-size: 15px; }
button:disabled, input:disabled { opacity: .55; cursor: default; }
:where(button, select, a, input):focus-visible { outline: 2px solid var(--ui-accent); outline-offset: 2px; }
@media (max-width: 900px) {
  .player-controls { grid-template-columns: 35px minmax(45px, 1fr) auto; gap: 8px 10px; }
  .play-button { width: 35px; height: 35px; }
  .player-tools { grid-column: 2 / -1; justify-content: flex-end; flex-wrap: wrap; }
}
@media (max-width: 430px) {
  .player { padding: 9px; }
  .player-tools { grid-column: 1 / -1; }
}
</style>
