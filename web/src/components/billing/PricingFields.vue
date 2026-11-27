<script setup lang="ts">
import { computed } from 'vue'
import type { Pricing } from '../../services/billing'

const pricing = defineModel<Pricing>({ required: true })

const monthly = computed({
  get: () => pricing.value.monthly_cents / 100,
  set: (value: number | undefined) => { pricing.value.monthly_cents = Math.round((value ?? 0) * 100) }
})
const perMinute = computed({
  get: () => pricing.value.minute_cents / 100,
  set: (value: number | undefined) => { pricing.value.minute_cents = Math.round((value ?? 0) * 100) }
})
function setBasis(value: Pricing['monthly_basis']) {
  pricing.value.monthly_basis = value
  pricing.value.exclusive = value === 'number'
}
</script>

<template>
  <div class="price-fields">
    <el-form-item label="月费收取方式" required>
      <el-select :model-value="pricing.monthly_basis" @change="setBasis">
        <el-option value="user" label="按用户" />
        <el-option value="number" label="按号码" />
      </el-select>
    </el-form-item>
    <el-form-item label="月费（元）" required>
      <el-input-number v-model="monthly" :min="0" :max="1000000" :precision="2" :step="1" controls-position="right" />
    </el-form-item>
    <el-form-item label="通话费（元/分钟）" required>
      <el-input-number v-model="perMinute" :min="0" :max="10000" :precision="2" :step="0.1" controls-position="right" />
    </el-form-item>
    <el-form-item label="通话计费规则">
      <el-select v-model="pricing.rounding">
        <el-option value="seconds" label="按实际接通秒数折算" />
        <el-option value="ceil_minute" label="每通向上取整到分钟" />
      </el-select>
    </el-form-item>
    <el-form-item label="号码专属">
      <el-switch v-model="pricing.exclusive" />
    </el-form-item>
    <el-form-item label="月费按生效天数折算">
      <el-switch v-model="pricing.prorate" />
    </el-form-item>
  </div>
</template>

<style scoped>
.price-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
@media (max-width: 520px) { .price-fields { grid-template-columns: 1fr; } }
</style>
