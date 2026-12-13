<script setup lang="ts">
import BackupCreator from './components/BackupCreator.vue'
import RestoreToNode from './components/RestoreToNode.vue'
import SystemRestore from './components/SystemRestore.vue'
</script>

<template>
  <div>
    <BackupCreator />
    <SystemRestore class="mt-4" />
    <RestoreToNode class="mt-4" />
  </div>
</template>
