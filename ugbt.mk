GOFILES := $(shell find . -name "*.go" -type f -not -path './.git/*' -not -path './ugreen_build/*')
WEBFILES := $(shell find dashboard_www -type f)
UPK_WWW_FILES := $(patsubst dashboard_www/%,rootfs_common/www/%,$(WEBFILES))
APPID := $(shell jq -rc '.info.app_id' project.json)
UPK_FILE=${CPU_ARCH}_${APPID}_${VERSION}.${BUILD_NUMBER_04D}.upk
SERV_FILE=node_exporter

rootfs_common/icon.png: dashboard_www/task-profiler-icon.png
	install -m 0644 dashboard_www/task-profiler-icon.png rootfs_common/icon.png

rootfs_common/www/%: dashboard_www/%
	install -d -m 0755 $(dir $@)
	install -m 0644 $< $@

${BUILD_DIR}/rootfs_done: rootfs_common/icon.png ${UPK_WWW_FILES}

${BUILD_DIR}/build-ok: ${BUILD_DIR}/pkgs/upk/${UPK_FILE}
	touch ${BUILD_DIR}/build-ok

${BUILD_DIR}/pack-ok: ${BUILD_DIR}/pkgs/upk/${UPK_FILE}
	rm -rf ${TARGET_DIR}
	install -d -m 0755 ${TARGET_DIR}
	cp -f ${BUILD_DIR}/pkgs/upk/* ${TARGET_DIR}/
	touch ${BUILD_DIR}/pack-ok

${BUILD_DIR}/rootfs/sbin/${SERV_FILE}: ${GOFILES} ${WEBFILES} go.mod go.sum
	go build ${GOPARAM} -o ${BUILD_DIR}/rootfs/sbin/${SERV_FILE} .

${BUILD_DIR}/rootfs/icon.png: rootfs_common/icon.png ${BUILD_DIR}/rootfs_done
	install -m 0644 rootfs_common/icon.png ${BUILD_DIR}/rootfs/icon.png

${BUILD_DIR}/pkgs/upk/${UPK_FILE}: ${BUILD_DIR}/rootfs/sbin/${SERV_FILE}\
		${BUILD_DIR}/rootfs/config.json\
		${BUILD_DIR}/rootfs/icon.png
	ugbt ugtools pack -d ${BUILD_DIR}

.PHONY: ${SERV_FILE}
${SERV_FILE}: ${BUILD_DIR}/rootfs/sbin/${SERV_FILE}
