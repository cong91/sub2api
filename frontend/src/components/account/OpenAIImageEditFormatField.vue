<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'

const props = defineProps<{ id: string; disabled?: boolean }>()
const model = defineModel<'passthrough' | 'url_array' | null>({ default: 'passthrough' })
const { t } = useI18n()
const options = computed(() => [
  ...(model.value === null ? [{ value: null, label: t('admin.accounts.openai.imageEditFormatUnknown'), disabled: true }] : []),
  { value: 'passthrough', label: t('admin.accounts.openai.imageEditFormatPassthrough') },
  { value: 'url_array', label: t('admin.accounts.openai.imageEditFormatUrlArray') }
])
const selectedLabel = computed(() => options.value.find(option => option.value === model.value)?.label)
</script>

<template>
  <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between sm:gap-4">
    <div class="min-w-0">
      <label :for="props.id" class="input-label mb-0">{{ t('admin.accounts.openai.imageEditFormat') }}</label>
      <p :id="`${props.id}-hint`" class="mt-1 text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.openai.imageEditFormatDesc') }}
      </p>
    </div>
    <div class="w-full shrink-0 sm:w-64">
      <Select
        :key="props.disabled ? 'disabled' : 'enabled'"
        :id="props.id"
        v-model="model"
        :disabled="props.disabled"
        :options="options"
        :aria-label="`${t('admin.accounts.openai.imageEditFormat')}: ${selectedLabel}`"
        :aria-describedby="`${props.id}-hint`"
        data-testid="openai-image-edit-format-select"
      />
    </div>
  </div>
</template>
