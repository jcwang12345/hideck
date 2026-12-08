<script lang="ts">
import type { Component } from 'vue'
import type { AccessRule } from '../utils/accessControl'

export type SidebarLink = AccessRule & { index: string; label: string; icon: Component }
export type SidebarSection = { index: string; label: string; icon: Component; children: SidebarLink[] }
export type SidebarEntry = SidebarLink | SidebarSection
</script>

<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import { ArrowDown } from '@element-plus/icons-vue'
import { ElIcon, ElPopover } from 'element-plus'
import { t } from '../i18n'

const props = defineProps<{
  entries: SidebarEntry[]
  activePath: string
  collapsed?: boolean
}>()

const navigationId = useId()
const activeSection = computed(() => props.entries.find(entry =>
  'children' in entry && entry.children.some(item => item.index === props.activePath))?.index)
const openSection = ref<string>()
const popupSection = ref<string>()

watch([() => props.activePath, activeSection, () => props.collapsed], () => {
  openSection.value = activeSection.value
  popupSection.value = undefined
}, { immediate: true })

function updatePopup(index: string, visible: boolean) {
  if (visible) popupSection.value = index
  else if (popupSection.value === index) popupSection.value = undefined
}
</script>

<template>
  <nav class="sidebar-navigation" :class="{ 'is-compact': collapsed }" :aria-label="t('nav.mainNav')">
    <ul class="sidebar-navigation-list">
      <li v-for="entry in entries" :key="entry.index">
        <template v-if="'children' in entry">
          <ElPopover
            v-if="collapsed"
            :visible="popupSection === entry.index"
            placement="right-start"
            trigger="click"
            :width="200"
            :hide-after="0"
            :persistent="false"
            popper-class="sidebar-navigation-popup"
            @update:visible="updatePopup(entry.index, $event)"
          >
            <template #reference>
              <button
                type="button"
                class="sidebar-nav-row sidebar-nav-section"
                :class="{ 'is-current-section': activeSection === entry.index }"
                :aria-label="entry.label"
                :aria-expanded="popupSection === entry.index"
                :aria-controls="popupSection === entry.index ? `${navigationId}-${entry.index}` : undefined"
                :title="entry.label"
              >
                <ElIcon class="sidebar-nav-icon" aria-hidden="true"><component :is="entry.icon" /></ElIcon>
              </button>
            </template>
            <div class="sidebar-nav-popup-title">{{ entry.label }}</div>
            <ul :id="`${navigationId}-${entry.index}`" class="sidebar-navigation-list" :aria-label="entry.label">
              <li v-for="item in entry.children" :key="item.index">
                <RouterLink
                  :to="item.index"
                  class="sidebar-nav-row sidebar-nav-link"
                  :class="{ 'is-current': activePath === item.index }"
                  @click="updatePopup(entry.index, false)"
                >
                  <ElIcon class="sidebar-nav-icon" aria-hidden="true"><component :is="item.icon" /></ElIcon>
                  <span>{{ item.label }}</span>
                </RouterLink>
              </li>
            </ul>
          </ElPopover>
          <template v-else>
            <button
              type="button"
              class="sidebar-nav-row sidebar-nav-section"
              :class="{ 'is-current-section': activeSection === entry.index }"
              :aria-expanded="openSection === entry.index"
              :aria-controls="`${navigationId}-${entry.index}`"
              @click="openSection = openSection === entry.index ? undefined : entry.index"
            >
              <ElIcon class="sidebar-nav-icon" aria-hidden="true"><component :is="entry.icon" /></ElIcon>
              <span>{{ entry.label }}</span>
              <ElIcon class="sidebar-nav-chevron" aria-hidden="true"><ArrowDown /></ElIcon>
            </button>
            <ul v-show="openSection === entry.index" :id="`${navigationId}-${entry.index}`" class="sidebar-navigation-list sidebar-nav-children">
              <li v-for="item in entry.children" :key="item.index">
                <RouterLink :to="item.index" class="sidebar-nav-row sidebar-nav-link" :class="{ 'is-current': activePath === item.index }">
                  <ElIcon class="sidebar-nav-icon" aria-hidden="true"><component :is="item.icon" /></ElIcon>
                  <span>{{ item.label }}</span>
                </RouterLink>
              </li>
            </ul>
          </template>
        </template>
        <RouterLink
          v-else
          :to="entry.index"
          class="sidebar-nav-row sidebar-nav-link sidebar-nav-direct"
          :class="{ 'is-current': activePath === entry.index }"
          :aria-label="collapsed ? entry.label : undefined"
          :title="collapsed ? entry.label : undefined"
        >
          <ElIcon class="sidebar-nav-icon" aria-hidden="true"><component :is="entry.icon" /></ElIcon>
          <span v-if="!collapsed">{{ entry.label }}</span>
        </RouterLink>
      </li>
    </ul>
  </nav>
</template>

<style scoped>
.sidebar-navigation {
  max-height: calc(100vh - 142px);
  padding: 12px 8px;
  overflow-y: auto;
  scrollbar-width: thin;
}

.sidebar-navigation-list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.sidebar-nav-row {
  position: relative;
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  min-height: 40px;
  padding: 6px 10px;
  margin-bottom: 3px;
  border-radius: var(--ui-radius-nav);
  color: var(--ui-nav-text);
  font-size: 13px;
  text-align: left;
}

.sidebar-nav-row:hover {
  background: color-mix(in srgb, var(--ui-selected) 62%, transparent);
}

.sidebar-nav-row:focus-visible {
  outline: 2px solid var(--ui-accent);
  outline-offset: -2px;
}

.sidebar-nav-section,
.sidebar-nav-direct {
  font-weight: 600;
}

.sidebar-nav-chevron {
  margin-inline-start: auto;
  color: var(--ui-nav-muted);
}

.sidebar-nav-section[aria-expanded="true"] .sidebar-nav-chevron {
  transform: rotate(180deg);
}

.sidebar-nav-icon {
  font-size: 18px;
  flex: 0 0 18px;
}

.sidebar-nav-children {
  margin: 0 0 6px 19px;
  padding-inline-start: 7px;
  border-inline-start: 1px solid var(--ui-border);
}

.sidebar-nav-children .sidebar-nav-row {
  min-height: 36px;
}

.sidebar-nav-children .sidebar-nav-icon,
:global(.sidebar-navigation-popup) .sidebar-nav-icon {
  font-size: 16px;
  flex-basis: 16px;
}

.sidebar-nav-row.is-current-section {
  color: var(--ui-nav-active);
}

.sidebar-nav-row.is-current,
.is-compact .sidebar-nav-row.is-current-section {
  background: var(--sidebar-menu-active-bg, var(--ui-selected));
  color: var(--ui-nav-active);
}

.sidebar-nav-row.is-current::before {
  position: absolute;
  inset-block: 8px;
  inset-inline-start: 0;
  width: 2px;
  border-radius: 2px;
  background: var(--ui-accent);
  content: '';
}

.is-compact .sidebar-nav-row {
  width: 40px;
  margin-inline: auto;
  justify-content: center;
  padding: 0;
}

.sidebar-nav-popup-title {
  margin-bottom: 5px;
  padding-inline: 10px;
  color: var(--ui-nav-muted);
  font-size: 12px;
  font-weight: 600;
}

:global(.el-popper.sidebar-navigation-popup) {
  padding: 7px;
  border-color: var(--ui-border);
  background: var(--ui-nav-surface);
}
</style>
