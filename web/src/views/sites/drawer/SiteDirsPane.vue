<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<script setup lang="ts">
import { computed, toRef } from 'vue'
import { useI18n } from 'vue-i18n'
import type { SiteView } from '@/api/sites'
import Card from '@/components/common/Card.vue'
import FormField from '@/components/common/FormField.vue'
import KeyValueList from '@/components/common/KeyValueList.vue'
import KeyValueRow from '@/components/common/KeyValueRow.vue'
import Notice from '@/components/common/Notice.vue'
import SwitchField from '@/components/common/SwitchField.vue'
import TagInput from '@/components/common/TagInput.vue'
import { appDirOf, hasWritable, servesFiles, siteFolder, type SiteField } from '@/sites/form'
import { MAX_INDEX, MAX_WRITABLE, isIndexName, isRelativePath } from '@/sites/validate'
import SaveBar from './SaveBar.vue'
import SiteDirField from './SiteDirField.vue'
import { useSitePane } from './useSitePane'

// Where the site's files are and who may write them: the site folder's
// layout (app/ for the files, tmp/ private), the web root and index files
// (static and PHP) or the working directory (apps), chosen among the
// folders in app/, the directories the runtime user may write, and whether
// links to files of other owners are served (static and PHP).
const props = defineProps<{ site: SiteView; canManage: boolean }>()

const { t } = useI18n()
const site = toRef(props, 'site')
const isApp = computed(() => props.site.type === 'app')
const fields = computed<SiteField[]>(() => [
  ...(servesFiles(props.site.type) ? (['root', 'index'] as const) : []),
  ...(isApp.value ? (['app.workDir'] as const) : []),
  ...(hasWritable(props.site.type) ? (['writable'] as const) : []),
])
const { form, errors, saving, error, dirty, busy, save, reset } = useSitePane(site, fields.value)

const disabled = computed(() => !props.canManage || busy.value)
const isWritable = (path: string) => path !== '' && isRelativePath(path)
const appDir = computed(() => appDirOf(props.site))
</script>

<template>
  <Card :title="t('sites.dirs.location')" :level="3" flush>
    <KeyValueList>
      <KeyValueRow :label="t('sites.overview.appDir')" mono><span dir="ltr">{{ appDir }}</span></KeyValueRow>
      <KeyValueRow v-if="servesFiles(site.type)" :label="t('common.field.root')" mono>
        <span dir="ltr">{{ siteFolder(site, site.root) }}</span>
      </KeyValueRow>
      <KeyValueRow v-if="isApp" :label="t('common.field.app.workDir')" mono>
        <span dir="ltr">{{ siteFolder(site, site.app?.workDir) }}</span>
      </KeyValueRow>
      <KeyValueRow :label="t('sites.dirs.tmpDir')" mono><span dir="ltr">{{ site.dir }}/tmp</span></KeyValueRow>
      <KeyValueRow :label="t('sites.overview.owner')" mono><span dir="ltr">{{ site.owner }}</span></KeyValueRow>
      <KeyValueRow :label="t('sites.overview.runner')" mono><span dir="ltr">{{ site.runner }}</span></KeyValueRow>
    </KeyValueList>
  </Card>
  <p class="m-0 text-detail text-muted-foreground">
    {{ t('sites.overview.users', { appDir, owner: site.owner, runner: site.runner }) }}
  </p>
  <p class="m-0 text-detail text-muted-foreground">{{ t('sites.dirs.layout', { dir: site.dir }) }}</p>

  <Card :title="isApp ? t('sites.dirs.settingsApp') : t('sites.dirs.settings')" :level="3">
    <div class="flex flex-col gap-5">
      <template v-if="servesFiles(site.type)">
        <SiteDirField
          id="site-dirs-root"
          v-model="form.root"
          :label="t('common.field.root')"
          :hint="t('sites.dirs.rootHint')"
          :error="errors.root"
          :code="site.code"
          :app-dir="appDir"
          :placeholder="t('sites.overview.rootDefault')"
          :disabled="disabled"
        />
        <FormField id="site-dirs-index" :label="t('common.field.index')" :hint="t('sites.form.indexHint')" :error="errors.index">
          <template #default="field">
            <TagInput
              v-bind="field"
              v-model="form.index"
              :valid="isIndexName"
              :max="MAX_INDEX"
              mono
              placeholder="index.html"
              :disabled="disabled"
            />
          </template>
        </FormField>
        <SwitchField
          id="site-dirs-symlinks"
          v-model="form.allowSymlinks"
          :label="t('sites.dirs.allowSymlinks')"
          :hint="t('sites.dirs.allowSymlinksHint')"
          :disabled="disabled"
        />
        <Notice v-if="form.allowSymlinks" tone="info">{{ t('sites.dirs.allowSymlinksRisk') }}</Notice>
      </template>
      <SiteDirField
        v-if="isApp"
        id="site-dirs-workdir"
        v-model="form.app.workDir"
        :label="t('common.field.app.workDir')"
        :hint="t('sites.dirs.workDirHint')"
        :error="errors['app.workDir']"
        :code="site.code"
        :app-dir="appDir"
        :placeholder="t('sites.overview.rootDefault')"
        :disabled="disabled"
      />
      <FormField
        v-if="hasWritable(site.type)"
        id="site-dirs-writable"
        :label="t('common.field.writable')"
        :hint="isApp ? t('sites.app.writableHint') : t('sites.form.writableHint')"
        :error="errors.writable"
      >
        <template #default="field">
          <TagInput
            v-bind="field"
            v-model="form.writable"
            :valid="isWritable"
            :max="MAX_WRITABLE"
            mono
            placeholder="uploads"
            :disabled="disabled"
          />
        </template>
      </FormField>
    </div>
  </Card>

  <SaveBar v-if="canManage" :dirty="dirty" :saving="saving" :applying="busy && !saving" :error="error" @save="save" @reset="reset" />
</template>
