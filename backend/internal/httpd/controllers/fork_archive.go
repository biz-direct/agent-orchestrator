package controllers

// archiveDeletesArtifacts is the fork's override of upstream #6630: archiving a
// session never deletes its artifacts, whatever the request asks for.
const archiveDeletesArtifacts = false
