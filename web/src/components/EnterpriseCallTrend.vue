<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { use } from 'echarts/core'
import { BarChart, LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import type { EChartsOption } from 'echarts'
import VChart from 'vue-echarts'
import { DataBarVertical24Regular } from '@vicons/fluent'
import type { EnterpriseDashboardDay } from '../services/enterprises'

use([BarChart, LineChart, GridComponent, TooltipComponent, CanvasRenderer])

const props = defineProps<{ days?: EnterpriseDashboardDay[] }>()
const panel = ref<HTMLElement>()
const colors = ref({ text: '#334766', grid: '#e4ebf5', blue: '#005bef', bars: '#9fc5ff', surface: '#ffffff' })
let themeObserver: MutationObserver | undefined

function updateColors() {
  if (!panel.value) return
  const style = getComputedStyle(panel.value)
  colors.value = {
    text: style.getPropertyValue('--dashboard-muted').trim(),
    grid: style.getPropertyValue('--dashboard-border').trim(),
    blue: style.getPropertyValue('--dashboard-blue').trim(),
    bars: style.getPropertyValue('--dashboard-bars').trim(),
    surface: style.getPropertyValue('--ui-surface').trim()
  }
}

onMounted(() => {
  updateColors()
  themeObserver = new MutationObserver(updateColors)
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
})
onBeforeUnmount(() => themeObserver?.disconnect())

const hasCalls = computed(() => props.days?.some(day => day.calls > 0))
const percent = new Intl.NumberFormat('zh-CN', { style: 'percent', maximumFractionDigits: 1 })
const options = computed((): { calls: EChartsOption; rate: EChartsOption } => {
  const days = props.days ?? []
  const { text, grid, blue, bars, surface } = colors.value
  const showPointLabels = days.length <= 7
  const rates = days.map(day => day.calls ? Math.round(1000 * day.answered / day.calls) / 10 : null)
  const knownRates = rates.filter(rate => rate !== null)
  const lowestRate = Math.max(0, Math.floor((Math.min(...knownRates) - 5) / 10) * 10)
  const highestRate = Math.min(100, Math.ceil((Math.max(...knownRates) + 5) / 10) * 10)
  const rateBounds = knownRates.length ? { min: lowestRate, max: highestRate } : { min: 0, max: 100 }
  const base: EChartsOption = {
    animation: false,
    textStyle: { fontFamily: 'inherit', color: text },
    grid: { top: 20, bottom: 7, left: 8, right: 12, outerBoundsMode: 'same' },
    tooltip: {
      trigger: 'axis',
      confine: true,
      backgroundColor: surface,
      borderColor: grid,
      textStyle: { color: text }
    },
    xAxis: {
      type: 'category',
      data: days.map(day => day.date),
      axisLabel: { formatter: (date: string) => date.slice(5), color: text, hideOverlap: true },
      axisLine: { lineStyle: { color: grid } },
      axisTick: { show: false }
    }
  }
  const axis = { type: 'value' as const, splitNumber: 4, axisLabel: { color: text }, splitLine: { lineStyle: { color: grid } } }
  return {
    calls: {
      ...base,
      yAxis: { ...axis, minInterval: 1 },
      series: [{
        name: '通话数',
        type: 'bar',
        data: days.map(day => day.calls),
        barMaxWidth: 70,
        itemStyle: { color: bars, borderRadius: [4, 4, 0, 0] },
        label: { show: showPointLabels, position: 'top', color: text }
      }]
    },
    rate: {
      ...base,
      yAxis: { ...axis, ...rateBounds, minInterval: 5, axisLabel: { ...axis.axisLabel, formatter: '{value}%' } },
      tooltip: { ...base.tooltip, valueFormatter: value => typeof value === 'number' ? percent.format(value / 100) : '—' },
      series: [{
        name: '接通率',
        type: 'line',
        data: rates,
        showSymbol: showPointLabels || knownRates.length < rates.length,
        symbol: 'emptyCircle',
        symbolSize: 7,
        itemStyle: { color: blue },
        lineStyle: { color: blue, width: 3 },
        areaStyle: { color: blue, opacity: 0.09 },
        label: { show: showPointLabels, position: 'top', color: text, formatter: '{c}%' }
      }]
    }
  }
})
</script>

<template>
  <section ref="panel" class="ui-card trend-panel" aria-labelledby="enterprise-trend">
    <h2 id="enterprise-trend"><DataBarVertical24Regular aria-hidden="true" />通话趋势</h2>
    <div v-if="hasCalls" class="trend-grid">
      <div class="trend-plot">
        <h3>通话数（次）</h3>
        <VChart class="trend-chart" :option="options.calls" autoresize aria-hidden="true" />
      </div>
      <div class="trend-plot">
        <h3>接通率</h3>
        <VChart class="trend-chart" :option="options.rate" autoresize aria-hidden="true" />
      </div>
      <table class="sr-only">
        <caption>每日通话统计</caption>
        <thead><tr><th scope="col">日期</th><th scope="col">通话数</th><th scope="col">接通率</th></tr></thead>
        <tbody>
          <tr v-for="day in days" :key="day.date">
            <th scope="row">{{ day.date }}</th>
            <td>{{ day.calls }}</td>
            <td>{{ day.calls ? percent.format(day.answered / day.calls) : '—' }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-else class="trend-empty">
      <DataBarVertical24Regular aria-hidden="true" />
      <p>{{ days ? '所选日期和方向暂无已结束的通话' : '暂未提供趋势数据' }}</p>
      <span v-if="days">可扩大日期范围或切换通话方向</span>
    </div>
  </section>
</template>

<style scoped>
.trend-panel { min-width: 0; padding: 16px 22px 15px; border-color: var(--dashboard-border); }
.trend-panel h2 { display: flex; align-items: center; gap: 9px; margin: 0 0 14px; font-size: 20px; font-weight: 720; }
.trend-panel h2 svg { width: 23px; height: 23px; color: var(--dashboard-blue); }
.trend-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
.trend-plot { min-width: 0; padding: 0 18px 0 0; }
.trend-plot + .trend-plot { border-left: 1px solid var(--dashboard-border); padding: 0 0 0 18px; }
.trend-plot h3 { margin: 0 0 2px; color: var(--dashboard-muted); font-size: 14px; font-weight: 650; }
.trend-chart { height: clamp(154px, 20vh, 204px); width: 100%; }
.trend-empty { min-height: 150px; display: grid; align-content: center; justify-items: center; gap: 7px; text-align: center; color: var(--dashboard-muted); }
.trend-empty svg { width: 25px; height: 25px; color: var(--dashboard-blue); }
.trend-empty p { margin: 0; font-weight: 600; color: var(--dashboard-ink); }
.trend-empty span { font-size: 13px; }
@media (max-width: 850px) {
  .trend-grid { grid-template-columns: minmax(0, 1fr); gap: 15px; }
  .trend-plot, .trend-plot + .trend-plot { padding: 0; border: 0; }
  .trend-plot + .trend-plot { border-top: 1px solid var(--dashboard-border); padding-top: 14px; }
}
</style>
